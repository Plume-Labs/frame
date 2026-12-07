package inference

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	framev1beta1 "github.com/Plume-Labs/frame/api/frame/v1beta1"
	servicesv1beta1 "github.com/Plume-Labs/frame/api/services/v1beta1"
)

// rollout is an instance with a ready pod, whose server answers or not.
type rollout struct {
	*adoption
	answer error
}

func newRollout(t *testing.T, owned bool) *rollout {
	t.Helper()
	a := newAdoption(t, func(_ *appsv1.Deployment, svc *servicesv1beta1.FrameService, m *servicesv1beta1.InferenceModel) {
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
	r.svc.Status.Rollout.Trying.Since = metav1.NewTime(time.Now().Add(-d))
}

// restart forgets all but what is stored.
func (r *rollout) restart() { r.p = &Provider{7680, r.c, r.c, r.p.ask} }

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
	for age, want := range map[time.Duration]string{time.Minute: "CrashLoopBackOff", 3 * time.Minute: "RollingBack"} {
		r := newRollout(t, false)
		r.reconcile("Adopted")
		r.svc.Spec.Parameters["contextLength"] = "65536"
		r.approve()
		r.ready(0)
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
		r.bumpGeneration()
		r.age(age)
		r.reconcile(want)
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
	r.svc.Status.Rollout.Trying.Since = metav1.NewTime(time.Now().Add(-31 * time.Minute))
	r.reconcile("RollingBack")
	r.svc.Status.Rollout.Failed.Since = metav1.NewTime(time.Now().Add(5 * time.Second))
	r.reconcile("RolloutInProgress")
	if !slices.Equal(r.args(), good) {
		t.Fatal("the same approval served twice")
	}
}

func (r *rollout) setCode() {
	r.t.Helper()
	r.svc.Spec.Parameters[acceptChangesParam] = framev1beta1.ParameterValue(r.svc.Status.Rollout.Pending.Code)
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
	for k, v := range map[string]framev1beta1.ParameterValue{
		"parallel": "2", "threads": "6", "reasoningBudget": "0", "images": "false",
	} {
		r.svc.Spec.Parameters[k] = v
	}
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
