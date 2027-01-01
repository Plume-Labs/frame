package inference

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
)

// rollout is an instance with a ready pod, whose server answers or not.
type rollout struct {
	*adoption
	answer error
}

func newRollout(t *testing.T, owned bool) *rollout {
	t.Helper()
	a := newAdoption(t, func(_ *appsv1.Deployment, svc *servicesv1beta1.HearthService, m *servicesv1beta1.InferenceModel) {
		if owned {
			svc.Name = "own"
			delete(svc.Spec.Parameters, adoptParam)
			m.Spec.HFRepo = ""
		}
	})
	r := &rollout{adoption: a}
	a.p.ask = func(context.Context, string, string) error { return r.answer }
	labels := map[string]string{"app": a.svc.Name}
	if !owned {
		labels = a.deployment().Spec.Selector.MatchLabels
	}
	if err := a.c.Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: a.svc.Namespace, Labels: labels},
		Status: corev1.PodStatus{
			PodIP:      "192.0.2.1",
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

// update stores an object, status included.
func (r *rollout) update(o client.Object) error {
	want := o.DeepCopyObject().(client.Object)
	if err := r.c.Update(context.Background(), o); err != nil {
		return err
	}
	want.SetResourceVersion(o.GetResourceVersion())
	if err := r.c.Status().Update(context.Background(), want); err != nil {
		return err
	}
	o.SetResourceVersion(want.GetResourceVersion())
	return nil
}

// ready sets whether the Deployment has a ready replica.
func (r *rollout) ready(n int32) {
	r.t.Helper()
	d := r.deployment()
	d.Status.ReadyReplicas, d.Status.UpdatedReplicas = n, n
	if err := r.update(d); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rollout) args() []string { return r.deployment().Spec.Template.Spec.Containers[0].Args }

// approve sets the code in status, and moves the generation as the API server does.
func (r *rollout) approve() {
	r.t.Helper()
	r.svc.Spec.Parameters[acceptChangesParam] = r.approval()
	if r.svc.Status.Rollout.Pending == nil || r.svc.Status.Rollout.Pending.Code != string(r.svc.Spec.Parameters[acceptChangesParam]) {
		r.t.Fatal("the code is not in status on its own")
	}
}

func (r *rollout) bumpGeneration() {
	r.t.Helper()
	d := r.deployment()
	d.Generation++
	d.Status.ObservedGeneration = d.Generation
	if err := r.update(d); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rollout) age(d time.Duration) {
	past := time.Now().Add(-d)
	r.svc.Status.Rollout.Trying.Since = metav1.NewTime(past)
	r.p.watches.Store(r.svc.UID, watch{r.svc.Status.Rollout.Trying.Settings, past})
}

// blockedFor says how long the pod has been seen stuck.
func (r *rollout) blockedFor(d time.Duration) {
	r.svc.Status.Rollout.Trying.BlockedSince = new(metav1.NewTime(time.Now().Add(-d)))
}

// restart forgets all but what is stored.
func (r *rollout) restart() {
	p := New(7680, r.c, r.c)
	p.ask, r.p = r.p.ask, p
}

func TestAnApprovedChangeThatDoesNotStartIsUndoneOnce(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	good := r.args()
	if r.svc.Status.Rollout.LastGood == nil {
		t.Fatal("a server that answers is not the last good one")
	}
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.ready(0)
	r.reconcile("RolloutInProgress")
	// Stored before the server changes: the other order loses what to undo.
	r.wantWrites("status chat", "update chat")
	r.bumpGeneration()
	tried := r.args()

	r.age(29 * time.Minute)
	r.reconcile("RolloutInProgress")
	r.wantWrites()

	r.restart()
	r.age(31 * time.Minute)
	r.reconcile("RollingBack")
	r.wantWrites("status chat")
	// The manager stops here, and another takes over from status.
	r.restart()
	r.reconcile("RolledBack")
	r.wantWrites("update chat")
	r.bumpGeneration()
	if !slices.Equal(r.args(), good) {
		t.Fatalf("back to %v, want %v", r.args(), good)
	}

	// The old code is spent, and nothing is tried again by itself.
	r.ready(1)
	for range 3 {
		if msg := r.reconcile("RolledBack"); !strings.Contains(msg, "the last ones that did are back") {
			t.Fatal(msg)
		}
		r.wantWrites()
	}
	// Nor is a hand edit undone, to the very settings that failed.
	d := r.deployment()
	d.Spec.Template.Spec.Containers[0].Args = tried
	d.Generation++
	d.Status.ObservedGeneration = d.Generation
	if err := r.update(d); err != nil {
		t.Fatal(err)
	}
	r.reconcile("Adopted")
	r.wantWrites()
}

func TestAChangeThatAnswersIsTheOneToReturnToNext(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.reconcile("Adopted")
	ro := r.svc.Status.Rollout
	if ro.Trying != nil || ro.Failed != nil || !slices.Equal(ro.LastGood.Args, r.args()) || ro.LastGood.Parameters["contextLength"] != "65536" {
		t.Fatalf("%+v", ro)
	}
	if !slices.Equal(ro.Served, []string{"example-moe"}) {
		t.Fatalf("served %v", ro.Served)
	}
}

func TestAServerThatStartsAndDoesNotAnswerIsUndone(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	good := r.args()
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.answer = errors.New("no answer")
	r.reconcile(reasonTrying)
	r.age(31 * time.Minute)
	r.bumpGeneration()
	r.reconcile("RollingBack")
	r.reconcile("RolledBack")
	if !slices.Equal(r.args(), good) {
		t.Fatal("not undone")
	}
}

// A second change that waits for approval must not hold up undoing the first.
func TestAFailedChangeIsUndoneWhileAnotherWaits(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	good := r.args()
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.ready(0)
	r.reconcile("RolloutInProgress")
	r.bumpGeneration()
	r.svc.Spec.Parameters["contextLength"] = "32768"
	r.reconcile("TemplateDiffers")
	r.age(31 * time.Minute)
	r.reconcile("RollingBack")
	r.reconcile("RolledBack")
	if !slices.Equal(r.args(), good) {
		t.Fatal("not undone")
	}
}

func TestAStoppedServerIsNotAFailedOne(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.ready(0)
	r.reconcile("RolloutInProgress")
	d := r.deployment()
	d.Generation++
	d.Status.ObservedGeneration = d.Generation
	d.Spec.Replicas = new(int32)
	if err := r.update(d); err != nil {
		t.Fatal(err)
	}
	r.age(time.Hour)
	r.reconcile("Stopped")
	r.wantWrites()
	d.Spec.Replicas = new(int32(1))
	if err := r.update(d); err != nil {
		t.Fatal(err)
	}
	r.reconcile("RolloutInProgress")
	r.wantWrites()
}

// A server that never answered is nothing to go back to.
func TestNothingIsUndoneWithoutSettingsThatWorked(t *testing.T) {
	r := newRollout(t, false)
	r.answer = errors.New("no answer")
	r.reconcile("Adopted")
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.ready(0)
	r.reconcile("RolloutInProgress")
	r.bumpGeneration()
	r.age(time.Hour)
	for range 2 {
		r.reconcile("RolloutInProgress")
		r.wantWrites()
	}
}

func TestAStuckPodIsUndoneSooner(t *testing.T) {
	for blocked, want := range map[time.Duration]string{time.Minute: "CrashLoopBackOff", 3 * time.Minute: "RollingBack"} {
		r := newRollout(t, false)
		r.reconcile("Adopted")
		r.svc.Spec.Parameters["contextLength"] = "65536"
		r.approve()
		r.ready(0)
		r.reconcile("RolloutInProgress")
		r.bumpGeneration()
		// It took its time before that, and that does not count.
		r.age(20 * time.Minute)
		var pod corev1.Pod
		if err := r.c.Get(context.Background(), client.ObjectKey{Namespace: r.svc.Namespace, Name: "pod"}, &pod); err != nil {
			t.Fatal(err)
		}
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		}}
		if err := r.update(&pod); err != nil {
			t.Fatal(err)
		}
		r.reconcile("CrashLoopBackOff")
		r.blockedFor(blocked)
		r.reconcile(want)
		if want == "RollingBack" {
			continue
		}
		pod.Status.ContainerStatuses = nil
		if err := r.update(&pod); err != nil {
			t.Fatal(err)
		}
		r.reconcile("RolloutInProgress")
		if r.svc.Status.Rollout.Trying.BlockedSince != nil {
			t.Fatal("still counted as stuck")
		}
	}
}

func TestAnInstanceOfOurOwnIsUndoneAndRetriedOnlyOnRequest(t *testing.T) {
	r := newRollout(t, true)
	r.reconcile("RolloutInProgress")
	r.ready(1)
	r.reconcile("Provisioned")
	good := r.args()
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.ready(0)
	r.reconcile("RolloutInProgress")
	if slices.Equal(r.args(), good) {
		t.Fatal("the change was not applied")
	}
	r.age(31 * time.Minute)
	r.reconcile("RollingBack")
	r.restart()
	r.reconcile("RolloutInProgress")
	if !slices.Equal(r.args(), good) {
		t.Fatal("not undone")
	}
	r.ready(1)
	for range 3 {
		r.reconcile("RolledBack")
		r.wantWrites()
	}

	r.svc.Spec.Parameters[acceptChangesParam] = "0123456789abcdef"
	r.reconcile("RolledBack")
	r.wantWrites()
	r.setCode()
	r.ready(0)
	r.reconcile("RolloutInProgress")
	if slices.Equal(r.args(), good) {
		t.Fatal("not retried")
	}
	// That code was good once.
	r.age(31 * time.Minute)
	r.reconcile("RollingBack")
	r.svc.Status.Rollout.Failed.Since = metav1.NewTime(time.Now().Add(5 * time.Second))
	r.reconcile("RolloutInProgress")
	if !slices.Equal(r.args(), good) {
		t.Fatal("the same approval served twice")
	}
}

func (r *rollout) setCode() {
	r.t.Helper()
	r.svc.Spec.Parameters[acceptChangesParam] = hearthrackv1beta1.ParameterValue(r.svc.Status.Rollout.Pending.Code)
}

func TestTheTrialFollowsNoRedirectAndBelievesNoError(t *testing.T) {
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		ok      bool
	}{
		"answers":  {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }, true},
		"loading":  {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, false},
		"redirect": {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				asked++
				if req.Header.Get("Authorization") != "Bearer k" {
					t.Error("no key")
				}
				tc.handler(w, req)
			}))
			l, err := net.Listen("tcp", "127.0.0.1:8080")
			if err != nil {
				t.Skip(err)
			}
			_ = s.Listener.Close()
			s.Listener = l
			s.Start()
			defer s.Close()
			if err := askServer(context.Background(), "127.0.0.1", "k"); (err == nil) != tc.ok {
				t.Fatal(err)
			}
			if asked != 1 {
				t.Fatalf("asked %d times", asked)
			}
		})
	}
}

func TestAnInstancesOwnSettingsWinOverItsModels(t *testing.T) {
	r := newRollout(t, true)
	r.setModel(func(m *servicesv1beta1.InferenceModelSpec) { m.MMProj = "eyes.gguf" })
	maps.Copy(r.svc.Spec.Parameters, map[string]hearthrackv1beta1.ParameterValue{
		"parallel": "2", "threads": "6", "reasoningBudget": "0", "images": "false",
	})
	r.reconcile("RolloutInProgress")
	got := parseArgs(r.args())
	for flag, want := range map[string]string{"--parallel": "2", "--threads": "6", "--reasoning-budget": "0"} {
		if !slices.Equal(got[flag], []string{want}) {
			t.Errorf("%s is %q", flag, got[flag])
		}
	}
	if _, off := got["--no-mmproj"]; !off || got["--mmproj"] != nil {
		t.Errorf("images are still read: %v", r.args())
	}
	if cpu := r.deployment().Spec.Template.Spec.Containers[0].Resources.Limits.Cpu().String(); cpu != "6" {
		t.Errorf("the pod has %s CPUs", cpu)
	}
	for flag := range got {
		if !describable(flag) {
			t.Errorf("%s would refuse its own server", flag)
		}
	}
}

// The manager was away: it has not seen the server fail to start.
func TestTheClockOfATrialStartsWithWhoWatchesIt(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.ready(0)
	r.reconcile("RolloutInProgress")
	r.bumpGeneration()
	r.age(40 * time.Minute)
	r.restart()
	r.reconcile("RolloutInProgress")
	r.wantWrites()
}

// Handed back by hand, then taken again: what is there is what someone wants.
func TestNothingIsUndoneAfterAPause(t *testing.T) {
	for _, failed := range []bool{false, true} {
		r := newRollout(t, false)
		r.reconcile("Adopted")
		r.svc.Spec.Parameters["contextLength"] = "65536"
		r.approve()
		r.ready(0)
		r.reconcile("RolloutInProgress")
		r.bumpGeneration()
		r.age(40 * time.Minute)
		if failed {
			r.reconcile("RollingBack")
		}
		r.svc.Spec.Parameters[adoptParam] = adoptPaused
		r.reconcile("Paused")
		r.svc.Spec.Parameters[adoptParam] = "true"
		for range 3 {
			r.reconcile("RolloutInProgress")
			r.wantWrites()
		}
	}
}

// A hand edit during a trial ends it, whatever the age of what was tried.
func TestAHandEditEndsATrial(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.ready(0)
	r.reconcile("RolloutInProgress")
	r.age(time.Hour)
	d := r.deployment()
	d.Spec.Template.Spec.Containers[0].Args = append(slices.Clone(d.Spec.Template.Spec.Containers[0].Args), "--top-k", "7")
	if err := r.update(d); err != nil {
		t.Fatal(err)
	}
	r.bumpGeneration()
	for range 2 {
		r.reconcile("TemplateDiffers")
		r.wantWrites()
	}
	if r.svc.Status.Rollout.Trying != nil || r.svc.Status.Rollout.Failed != nil {
		t.Fatalf("%+v", r.svc.Status.Rollout)
	}
}

func TestADownloadIsGivenTheTimeItsSizeTakes(t *testing.T) {
	r := newRollout(t, false)
	r.setModel(func(m *servicesv1beta1.InferenceModelSpec) {
		m.HFRepo, m.WeightsMiB, m.CPUMoELayers = "example/moe-GGUF:Q4_K_M", 12000, 0
	})
	if got := r.p.startLimit(r.svc); got != 130*time.Minute {
		t.Fatalf("12000 MiB to download and %s", got)
	}
	r.svc.Status.Rollout.Served = []string{"example-moe"}
	if got := r.p.startLimit(r.svc); got != 30*time.Minute {
		t.Fatalf("nothing to download and %s", got)
	}
	r.svc.Status.Rollout.Served = nil
	r.svc.Spec.Parameters[startMinutesParam] = "5"
	if got := r.p.startLimit(r.svc); got != 5*time.Minute {
		t.Fatalf("asked for 5 minutes, %s", got)
	}
}

func TestABusyServerIsOneToReturnTo(t *testing.T) {
	r := newRollout(t, false)
	r.answer = errBusy
	r.reconcile("Adopted")
	if good := r.svc.Status.Rollout.LastGood; good == nil || good.Parameters["model"] == "" {
		t.Fatalf("%+v", good)
	}
}

func TestABusyServerIsOneToReturnToFromItsFirstChange(t *testing.T) {
	r := newRollout(t, false)
	r.answer = errBusy
	r.svc.Spec.Parameters["contextLength"] = "65536"
	good := r.args()
	r.approve()
	r.ready(1)
	answers := []error{errBusy, errors.New("answered 500"), errBusy}
	r.p.ask = func(context.Context, string, string) error {
		defer func() { answers = answers[1:] }()
		return answers[0]
	}
	r.reconcile(reasonTrying)
	if ro := r.svc.Status.Rollout; ro.LastGood == nil || !slices.Equal(ro.LastGood.Args, good) {
		t.Fatalf("%+v", ro)
	}
	// And as good a proof of the change itself.
	r.reconcile("Adopted")
	if ro := r.svc.Status.Rollout; ro.Trying != nil || !slices.Equal(ro.LastGood.Args, r.args()) {
		t.Fatalf("%+v", ro)
	}
}

// A manager with no way to the pods learns nothing: neither that a server works, nor
// that it does not.
func TestAServerTheManagerCannotReachIsLeftAlone(t *testing.T) {
	r := newRollout(t, false)
	r.answer = fmt.Errorf("%w: i/o timeout", errUnreachable)
	r.reconcile("Adopted")
	if good := r.svc.Status.Rollout.LastGood; good != nil {
		t.Fatalf("%+v", good)
	}
	r.answer = nil
	r.reconcile("Adopted")
	r.answer = fmt.Errorf("%w: i/o timeout", errUnreachable)
	r.svc.Spec.Parameters["contextLength"] = "65536"
	r.approve()
	r.reconcile(reasonTrying)
	changed := r.args()
	r.age(31 * time.Minute)
	r.bumpGeneration()
	r.reconcile("Adopted")
	if !slices.Equal(r.args(), changed) {
		t.Fatal("a server that runs was undone")
	}
}

func TestABusyServerIsToldFromOneOutOfReach(t *testing.T) {
	was := trialClient.Timeout
	trialClient.Timeout = 200 * time.Millisecond
	defer func() { trialClient.Timeout = was }()
	l, err := net.Listen("tcp", "127.0.0.2:"+strconv.Itoa(containerPort))
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = l.Close() }()
	// Nobody reads: the connection is made, and no answer comes.
	if err := askServer(context.Background(), "127.0.0.2", ""); !errors.Is(err, errBusy) {
		t.Fatal(err)
	}
	for _, ip := range []string{"127.0.0.3", "192.0.2.1"} { // refused, and lost
		if err := askServer(context.Background(), ip, ""); !errors.Is(err, errUnreachable) {
			t.Fatal(ip, err)
		}
	}
}

// An adopted decision model is tried on /v1/systemone too, or it never counts as one that worked.
func TestAnAdoptedDecisionModelIsALastGoodOne(t *testing.T) {
	r := newRollout(t, false)
	var m servicesv1beta1.InferenceModel
	if err := r.c.Get(context.Background(), client.ObjectKey{Name: string(r.svc.Spec.Parameters["model"])}, &m); err != nil {
		t.Fatal(err)
	}
	m.Spec.Decision = true
	if err := r.c.Update(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	r.answer = errors.New("answered 500") // /completion
	r.p.askDecision = func(context.Context, string, string) error { return nil }
	r.reconcile("Adopted")
	if ro := r.svc.Status.Rollout; ro == nil || ro.LastGood == nil {
		t.Fatal("an adopted decision model that answers is not recorded as one that worked")
	}
}
