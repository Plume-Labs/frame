package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

func strataModel() *servicesv1beta1.InferenceModel {
	return &servicesv1beta1.InferenceModel{
		ObjectMeta: metav1.ObjectMeta{Name: "big"},
		Spec: servicesv1beta1.InferenceModelSpec{
			WeightsMiB: 7600, Layers: 1, KVHeads: 1, HeadDim: 1, HostMemoryMiB: 43008, ContextLength: 131072, Threads: 16,
			Image:  "ghcr.io/niko1221/strata@sha256:" + strings.Repeat("a", 64),
			Strata: &servicesv1beta1.StrataModel{Family: "qwen4-35b-a3b", Model: "UD-Q4_K_XL", Vision: true},
		},
	}
}

// newStrata is the placement fixture's node, whose card a chat holds, and a Strata instance.
func newStrata(t *testing.T) *placement {
	t.Helper()
	a := newPlacement(t, strataModel(),
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Name: "big-data", Namespace: "added", Annotations: map[string]string{strataVolumeAnnotation: "helper"},
		}})
	delete(a.svc.Spec.Parameters, placementParam)
	a.svc.Spec.Parameters["model"], a.svc.Spec.Parameters["modelCache"] = "big", "big-data"
	a.p.ask = func(context.Context, string, string) error { return errors.New("asked as llama.cpp") }
	a.p.askStrata = func(context.Context, string, string) error { return nil }
	return a
}

// serve has the Deployment and a pod ready.
func (a *placement) serve() {
	a.t.Helper()
	d := a.deployment()
	d.Status.ReadyReplicas, d.Status.UpdatedReplicas, d.Status.ObservedGeneration = 1, 1, d.Generation
	if err := a.c.Status().Update(context.Background(), d); err != nil {
		a.t.Fatal(err)
	}
	if err := a.c.Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: a.svc.Namespace, Labels: map[string]string{"app": a.svc.Name}},
		Status: corev1.PodStatus{PodIP: "192.0.2.1",
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}); err != nil {
		a.t.Fatal(err)
	}
}

func (a *placement) editModel(edit func(*servicesv1beta1.InferenceModelSpec)) {
	a.t.Helper()
	var m servicesv1beta1.InferenceModel
	if err := a.c.Get(context.Background(), client.ObjectKey{Name: "big"}, &m); err != nil {
		a.t.Fatal(err)
	}
	edit(&m.Spec)
	if err := a.c.Update(context.Background(), &m); err != nil {
		a.t.Fatal(err)
	}
}

func TestStrataPod(t *testing.T) {
	a := newStrata(t)
	a.reconcile(rolloutInProgressReason)
	d := a.deployment()
	raw, err := yaml.Marshal(d.Spec.Template.Spec)
	if err != nil {
		t.Fatal(err)
	}
	const want = `automountServiceAccountToken: false
containers:
- env:
  - name: API_KEY
    valueFrom:
      secretKeyRef:
        key: apiKey
        name: helper-inference-key
  - name: CONTEXT
    value: "131072"
  - name: FAMILY
    value: qwen4-35b-a3b
  - name: MODEL
    value: UD-Q4_K_XL
  - name: PORT
    value: "8080"
  - name: TUNE
    value: skip
  - name: VISION
    value: "on"
  image: ghcr.io/niko1221/strata@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  livenessProbe:
    exec:
      command:
      - /opt/strata/terminal/python/bin/python3
      - -c
      - |
        import json, sys, urllib.request
        try:
            with urllib.request.urlopen("http://127.0.0.1:8080/health", timeout=5) as r:
                loaded = json.load(r).get("loaded")
        except Exception:
            sys.exit(0)
        sys.exit(loaded is False)
    failureThreshold: 15
    periodSeconds: 60
    timeoutSeconds: 10
  name: strata
  ports:
  - containerPort: 8080
  readinessProbe:
    httpGet:
      path: /health
      port: 8080
      scheme: HTTP
    timeoutSeconds: 5
  resources:
    limits:
      cpu: "16"
      memory: 42Gi
      nvidia.com/gpu: "1"
    requests:
      cpu: "16"
      memory: 42Gi
  securityContext:
    allowPrivilegeEscalation: false
    capabilities:
      drop:
      - ALL
  volumeMounts:
  - mountPath: /data
    name: model-cache
  - mountPath: /dev/shm
    name: shm
enableServiceLinks: false
nodeSelector:
  hearthrack.com/service-class: LOW
runtimeClassName: nvidia
securityContext:
  seccompProfile:
    type: RuntimeDefault
terminationGracePeriodSeconds: 120
volumes:
- name: model-cache
  persistentVolumeClaim:
    claimName: big-data
- emptyDir:
    medium: Memory
    sizeLimit: 2Gi
  name: shm
`
	if string(raw) != want {
		t.Fatalf("got:\n%s", raw)
	}
	if d.Spec.Strategy.Type != "Recreate" || d.Spec.Template.Annotations[apiKeyDigestAnnotation] == "" {
		t.Fatalf("got %+v", d.Spec)
	}

	// What the API server defaults is left alone, so a second pass writes nothing.
	d.Spec.Template.Spec.Containers[0].ImagePullPolicy = corev1.PullIfNotPresent
	d.Spec.Template.Spec.Containers[0].Ports[0].Protocol = corev1.ProtocolTCP
	d.Spec.Template.Spec.Containers[0].ReadinessProbe.PeriodSeconds = 10
	d.Spec.Template.Spec.Containers[0].LivenessProbe.SuccessThreshold = 1
	d.Spec.Template.Spec.Containers[0].Resources.Requests[gpuResource] = d.Spec.Template.Spec.Containers[0].Resources.Limits[gpuResource]
	if err := a.c.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	a.reconcile(rolloutInProgressReason)
	if got := a.deployment().ResourceVersion; got != d.ResourceVersion {
		t.Fatal("a second pass wrote the Deployment")
	}

	a.svc.Spec.Parameters[imagesParam] = no
	a.reconcile(rolloutInProgressReason)
	if got := a.deployment().Spec.Template.Spec.Containers[0].Env[6].Value; got != "off" {
		t.Fatalf("VISION=%s", got)
	}
}

func TestStrataRefusesWhatItDoesNotHave(t *testing.T) {
	for _, param := range []string{adoptParam, placementParam} {
		a := newStrata(t)
		a.svc.Spec.Parameters[param] = "1"
		wantRefusal(t, a.admit(), "no parameters."+param)
	}
	a := newStrata(t)
	delete(a.svc.Spec.Parameters, "modelCache")
	wantRefusal(t, a.admit(), "parameters.modelCache")

	a = newStrata(t)
	a.svc.Spec.Parameters[parallelParam] = "9"
	wantRefusal(t, a.admit(), "at most 8 requests")
	for _, none := range []hearthrackv1beta1.ParameterValue{"0", "-1"} { // no limit there, or nearly
		a = newStrata(t)
		a.svc.Spec.Parameters[reasoningBudgetParam] = none
		wantRefusal(t, a.admit(), "reasoningBudget is at least 1")
	}
	a = newStrata(t)
	a.svc.Spec.Parameters[parallelParam] = "2"
	a.editModel(func(m *servicesv1beta1.InferenceModelSpec) { m.Strata.Family = "other" })
	wantRefusal(t, a.admit(), "family qwen4-35b-a3b")

	for text, edit := range map[string]func(*servicesv1beta1.InferenceModelSpec){
		"hostMemoryMiB":             func(m *servicesv1beta1.InferenceModelSpec) { m.HostMemoryMiB = 0 },
		"needs image":               func(m *servicesv1beta1.InferenceModelSpec) { m.Image = "" },
		"needs 7681Mi, and the GPU": func(m *servicesv1beta1.InferenceModelSpec) { m.WeightsMiB = 7681 },
	} {
		a := newStrata(t)
		a.editModel(edit)
		wantRefusal(t, a.admit(), text)
	}

	if _, err := a.p.SizeModel(context.Background(), strataModel()); err != nil {
		t.Fatalf("the estimate of a model: %v", err)
	}
}

func TestStrataOverwritesNoVolumeButItsOwn(t *testing.T) {
	ctx := context.Background()
	a := newStrata(t)
	a.svc.Spec.Parameters["modelCache"] = defaultModelCache
	wantRefusal(t, a.admit(), "and not "+defaultModelCache)

	annotate := func(value string) func(*placement) error {
		return func(a *placement) error {
			var pvc corev1.PersistentVolumeClaim
			if err := a.c.Get(ctx, client.ObjectKey{Namespace: "added", Name: "big-data"}, &pvc); err != nil {
				return err
			}
			pvc.Annotations = map[string]string{strataVolumeAnnotation: value}
			return a.c.Update(ctx, &pvc)
		}
	}
	other := func(params map[string]hearthrackv1beta1.ParameterValue) func(*placement) error {
		return func(a *placement) error {
			return a.c.Create(ctx, &servicesv1beta1.HearthService{
				ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "added"},
				Spec:       servicesv1beta1.HearthServiceSpec{Type: "inference", Parameters: params},
			})
		}
	}
	pod := func(app string, phase corev1.PodPhase) func(*placement) error {
		return func(a *placement) error {
			return a.c.Create(ctx, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "added", Labels: map[string]string{"app": app}},
				Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "big-data", ReadOnly: true},
				}}}},
				Status: corev1.PodStatus{Phase: phase},
			})
		}
	}
	for name, c := range map[string]struct {
		edit func(*placement) error
		want string
	}{
		"no consent":              {annotate(""), reasonVolumeNotDedicated},
		"given to another":        {annotate("other"), reasonVolumeNotDedicated},
		"another HearthService's": {other(map[string]hearthrackv1beta1.ParameterValue{"model": "local", "modelCache": "big-data"}), reasonVolumeNotDedicated},
		"an adopted one's":        {other(map[string]hearthrackv1beta1.ParameterValue{"modelCache": "big-data", adoptParam: yes}), reasonVolumeNotDedicated},
		"another pod's":           {pod("x", corev1.PodRunning), reasonVolumeNotDedicated},
		"another, on another one": {other(map[string]hearthrackv1beta1.ParameterValue{"model": "local"}), rolloutInProgressReason},
		"a finished pod's":        {pod("x", corev1.PodSucceeded), rolloutInProgressReason},
		"its own pod's":           {pod("helper", corev1.PodRunning), rolloutInProgressReason},
	} {
		t.Run(name, func(t *testing.T) {
			a := newStrata(t)
			if err := c.edit(a); err != nil {
				t.Fatal(err)
			}
			a.reconcile(c.want)
			if c.want != reasonVolumeNotDedicated {
				return
			}
			key := client.ObjectKeyFromObject(a.svc)
			if err := a.c.Get(ctx, key, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
				t.Fatalf("a Deployment was written: %v", err)
			}
		})
	}
}

// The refusal is all a person sees: it names the claim and the annotation that gives it.
func TestStrataVolumeRefusalSaysHowToGiveIt(t *testing.T) {
	ctx := context.Background()
	a := newStrata(t)
	var pvc corev1.PersistentVolumeClaim
	if err := a.c.Get(ctx, client.ObjectKey{Namespace: "added", Name: "big-data"}, &pvc); err != nil {
		t.Fatal(err)
	}
	pvc.Annotations = nil
	if err := a.c.Update(ctx, &pvc); err != nil {
		t.Fatal(err)
	}
	got, err := a.p.Reconcile(ctx, a.svc)
	if err != nil || got.Reason != reasonVolumeNotDedicated {
		t.Fatalf("got %+v, %v, want %s", got, err, reasonVolumeNotDedicated)
	}
	want := "kubectl annotate pvc big-data -n added " + strataVolumeAnnotation + "=" + a.svc.Name
	if !strings.Contains(got.Message, want) {
		t.Fatalf("message %q does not give the command %q", got.Message, want)
	}
}

func TestStrataWaitsForTheCard(t *testing.T) {
	a := newStrata(t)
	wantRefusal(t, a.admit(), "stop chat/chat-0 first")
	// llama.cpp is let in as before.
	a.svc.Spec.Parameters["model"] = "local"
	if err := a.admit(); err != nil {
		t.Fatal(err)
	}
	a.svc.Spec.Parameters["model"] = "big"

	if err := a.c.Delete(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "chat-0", Namespace: "chat"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.admit(); err != nil {
		t.Fatal(err)
	}
	// Its own pod is no reason to refuse its next settings.
	if err := a.c.Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "own", Namespace: "added", Labels: map[string]string{"app": "helper"}},
		Spec: corev1.PodSpec{NodeName: "node", Containers: []corev1.Container{{
			Resources: corev1.ResourceRequirements{Limits: resources("", "", "1")}}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.admit(); err != nil {
		t.Fatal(err)
	}
	a.svc.Spec.ServiceClass = "HIGH"
	wantRefusal(t, a.admit(), "no node of service class HIGH has a card")
}

// A server that restarts has a pod with no node yet: the card is still its own.
func TestStrataWaitsForAPodThatWaitsForTheCard(t *testing.T) {
	for name, c := range map[string]struct {
		selector map[string]string
		gpu      string
		want     string
	}{
		"any node":         {nil, "1", "stop chat/chat-1 first"},
		"this node":        {map[string]string{serviceClassLabel: "LOW"}, "1", "stop chat/chat-1 first"},
		"another node":     {map[string]string{serviceClassLabel: "HIGH"}, "1", ""},
		"not for the card": {nil, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := newStrata(t)
			if err := a.c.Delete(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "chat-0", Namespace: "chat"}}); err != nil {
				t.Fatal(err)
			}
			if err := a.c.Create(context.Background(), &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "chat-1", Namespace: "chat"},
				Spec: corev1.PodSpec{NodeSelector: c.selector, Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Limits: resources("16", "", c.gpu)}}}},
				Status: corev1.PodStatus{Phase: corev1.PodPending},
			}); err != nil {
				t.Fatal(err)
			}
			if c.want != "" {
				wantRefusal(t, a.admit(), c.want)
			} else if err := a.admit(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// An administrator's key is read and never written: the manager has only get on it.
func TestAKeyGivenToTheInstance(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		annotation, key string
		owned           bool
		want            string
	}{
		"given":                    {"helper", "k", false, rolloutInProgressReason},
		"not given":                {"", "k", false, "ForeignObject"},
		"given to another":         {"other", "k", false, "ForeignObject"},
		"given, and another's":     {"helper", "k", true, "ForeignObject"},
		"given, and nothing in it": {"helper", "", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := newStrata(t)
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "helper-inference-key", Namespace: "added", Annotations: map[string]string{apiKeyAnnotation: c.annotation},
				},
				Data: map[string][]byte{apiKeyDataKey: []byte(c.key)},
			}
			if c.owned {
				secret.OwnerReferences = []metav1.OwnerReference{{
					APIVersion: "v1", Kind: "X", Name: "x", UID: "x", Controller: new(true),
				}}
			}
			if err := a.c.Create(ctx, secret); err != nil {
				t.Fatal(err)
			}
			readOnly := func(o client.Object) error {
				if _, ok := o.(*corev1.Secret); ok {
					return apierrors.NewForbidden(corev1.Resource("secrets"), o.GetName(), errors.New("get only"))
				}
				return nil
			}
			a.p.client = interceptor.NewClient(a.c.(client.WithWatch), interceptor.Funcs{
				Create: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.CreateOption) error {
					if err := readOnly(o); err != nil {
						return err
					}
					return w.Create(ctx, o, opts...)
				},
				Update: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
					if err := readOnly(o); err != nil {
						return err
					}
					return w.Update(ctx, o, opts...)
				},
			})
			result, err := a.p.Reconcile(ctx, a.svc)
			if result.Reason != c.want || (err != nil) != (c.want == "") {
				t.Fatalf("got %+v, %v", result, err)
			}
			if c.want != rolloutInProgressReason {
				key := client.ObjectKeyFromObject(a.svc)
				if err := a.c.Get(ctx, key, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
					t.Fatalf("a Deployment was written: %v", err)
				}
				return
			}
			if got := a.deployment().Spec.Template.Annotations[apiKeyDigestAnnotation]; got != apiKeyDigest(c.key) {
				t.Fatalf("the pod has another key: %s", got)
			}
			b, err := a.p.Bind(ctx, a.svc)
			if err != nil || !b.None || b.Data != nil || b.Endpoint == "" {
				t.Fatalf("bound %+v, %v", b, err)
			}
		})
	}
}

func TestStrataReturnsToTheSettingsThatWorked(t *testing.T) {
	a := newStrata(t)
	a.reconcile(rolloutInProgressReason)
	a.serve()
	a.reconcile("Provisioned")
	good := a.svc.Status.Rollout.LastGood
	if good == nil || good.Env["CONTEXT"] != "131072" || good.Args != nil {
		t.Fatalf("last good %+v", good)
	}

	a.p.askStrata = func(context.Context, string, string) error { return errors.New("no answer") }
	a.svc.Spec.Parameters["contextLength"] = "65536"
	if err := a.store(a.svc.Status.Rollout); err != nil {
		t.Fatal(err)
	}
	if err := a.c.Get(context.Background(), client.ObjectKeyFromObject(a.svc), a.svc); err != nil {
		t.Fatal(err)
	}
	a.reconcile(reasonTrying)
	if got := a.deployment().Spec.Template.Spec.Containers[0].Env[1].Value; got != "65536" {
		t.Fatalf("CONTEXT=%s", got)
	}
	a.age(50 * time.Minute) // past llama.cpp's limit, and not Strata's
	a.reconcile(reasonTrying)
	a.age(61 * time.Minute)
	a.reconcile(provider.ReasonRollingBack)
	a.reconcile(reasonRolledBack)
	if got := a.deployment().Spec.Template.Spec.Containers[0].Env[1].Value; got != "131072" {
		t.Fatalf("CONTEXT=%s after the rollback", got)
	}
	if got := a.svc.Status.Rollout.Pending.Changes; len(got) != 1 || got[0] != "CONTEXT: 131072, the model says 65536" {
		t.Fatalf("changes %v", got)
	}
}

func TestAnInstanceKeepsItsEngine(t *testing.T) {
	for _, c := range [][2]string{{"big", "local"}, {"local", "big"}} {
		a := newStrata(t)
		set := func(model string) { a.svc.Spec.Parameters["model"] = hearthrackv1beta1.ParameterValue(model) }
		set(c[0])
		a.reconcile(rolloutInProgressReason)
		before := a.deployment()
		set(c[1])
		a.reconcile(reasonEngineChange)
		if a.deployment().ResourceVersion != before.ResourceVersion {
			t.Fatal("the Deployment was written")
		}
		// And back, as if nothing happened.
		set(c[0])
		a.reconcile(rolloutInProgressReason)

		// Without its Deployment, what it would return to is still the other engine's.
		a.serve()
		a.p.ask = a.p.askStrata
		a.reconcile("Provisioned")
		if err := a.c.Delete(context.Background(), before); err != nil {
			t.Fatal(err)
		}
		set(c[1])
		a.reconcile(reasonEngineChange)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTheTrialRequestOfEachEngine(t *testing.T) {
	was := trialClient.Transport
	defer func() { trialClient.Transport = was }()
	var got string
	trialClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.String() + " " + r.Header.Get("Authorization") + " " + string(body)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	for _, c := range []struct {
		ask  func(context.Context, string, string) error
		want string
	}{
		{askServer, `POST http://192.0.2.1:8080/completion Bearer k {"prompt":"Hello","n_predict":1}`},
		{askDecision, `POST http://192.0.2.1:8080/v1/systemone Bearer k {"state":"Hello","questions":{"q":{"type":"noul","instructions":"Is this a greeting?"}}}`},
		{askStrata, `POST http://192.0.2.1:8080/v1/chat/completions Bearer k {"messages":[{"role":"user","content":"Hello"}],"max_tokens":1}`},
	} {
		if err := c.ask(context.Background(), "192.0.2.1", "k"); err != nil || got != c.want {
			t.Fatalf("got %s, %v", got, err)
		}
	}
}

// What the trial of 2026-12-08 settled on: two requests at once, and MTP.
func tuneStrata(m *servicesv1beta1.InferenceModelSpec) {
	m.Parallel, m.HostMemoryMiB = 2, 49152
	m.Strata.MTP, m.Strata.Prefill, m.Strata.ConversationCacheMiB = true, 2048, 3072
}

func TestStrataPinnedPod(t *testing.T) {
	a := newStrata(t)
	a.reconcile(rolloutInProgressReason)
	plain := a.deployment().Spec.Template.DeepCopy()

	a.editModel(tuneStrata)
	a.reconcile(rolloutInProgressReason)
	d := a.deployment()
	spec := &d.Spec.Template.Spec
	c := &spec.Containers[0]
	if got := c.Command; len(got) != 6 || got[0] != "/usr/bin/tini" || got[4] != strataScript || got[5] != "serve" {
		t.Fatalf("command %q", got)
	}
	if strings.Contains(strataScript, "$(") {
		t.Fatal("the kubelet would expand what is in the script")
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	for name, want := range map[string]string{"PARALLEL": "2", "MTP": "on", "PREFILL": "2048", "CONVERSATION_CACHE_MIB": "3072", "VISION": "on"} {
		if env[name] != want {
			t.Errorf("%s=%s", name, env[name])
		}
	}
	if got := c.Resources.Limits.Memory().String(); got != "48Gi" {
		t.Errorf("memory %s", got)
	}
	// All else is as it was.
	same := c.DeepCopy()
	same.Command, same.Env, same.Resources = nil, plain.Spec.Containers[0].Env, plain.Spec.Containers[0].Resources
	rest := spec.DeepCopy()
	rest.Containers[0], rest.InitContainers = *same, nil
	if !equality.Semantic.DeepEqual(*rest, plain.Spec) {
		t.Errorf("the rest of the pod changed: %+v", rest)
	}

	if len(spec.InitContainers) != 1 {
		t.Fatalf("%d init containers", len(spec.InitContainers))
	}
	prep := spec.InitContainers[0]
	if _, card := prep.Resources.Limits[gpuResource]; card || len(prep.Env) != 1 || prep.Env[0].Value != "void" {
		t.Errorf("the preparation has the card, or the key: %+v", prep)
	}
	if prep.Image != c.Image || prep.Command[4] != strataScript || prep.Command[5] != "prepare" || prep.VolumeMounts[0].MountPath != "/data" ||
		!equality.Semantic.DeepEqual(prep.SecurityContext, c.SecurityContext) {
		t.Errorf("preparation %+v", prep)
	}

	// What the API server defaults is left alone.
	spec.InitContainers[0].ImagePullPolicy = corev1.PullIfNotPresent
	spec.InitContainers[0].TerminationMessagePath = corev1.TerminationMessagePathDefault
	if err := a.c.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	a.reconcile(rolloutInProgressReason)
	if a.deployment().ResourceVersion != d.ResourceVersion {
		t.Fatal("a second pass wrote the Deployment")
	}

	// A preparation that fails is said in the status.
	if err := a.c.Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: a.svc.Namespace, Labels: map[string]string{"app": a.svc.Name}},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
			Name:  strataMTPName,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: 1, Message: "MTP could not be prepared",
			}},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := a.p.Reconcile(context.Background(), a.svc)
	if err != nil || !strings.Contains(got.Message, "MTP could not be prepared") {
		t.Fatalf("got %+v, %v", got, err)
	}

	// And back.
	a.editModel(func(m *servicesv1beta1.InferenceModelSpec) { m.Strata.MTP = false })
	a.reconcile("CrashLoopBackOff")
	if got := a.deployment().Spec.Template.Spec; len(got.InitContainers) != 0 || got.Containers[0].Command == nil {
		t.Fatalf("without MTP: %+v", got)
	}
	a.editModel(func(m *servicesv1beta1.InferenceModelSpec) { *m = strataModel().Spec })
	a.reconcile("CrashLoopBackOff")
	if got := a.deployment().Spec.Template; !equality.Semantic.DeepEqual(got, *plain) {
		t.Fatalf("not as it was: %+v", got)
	}

	// The instance may ask for it, too.
	a.svc.Spec.Parameters[parallelParam] = "1"
	a.reconcile("CrashLoopBackOff")
	if got := a.deployment().Spec.Template.Spec; got.Containers[0].Command == nil || len(got.InitContainers) != 0 {
		t.Fatalf("with parallel 1: %+v", got)
	}
}

// Each of them alone has the image's engine run, and not the newest.
func TestStrataPinsTheEngineForAnyOfThem(t *testing.T) {
	for name, edit := range map[string]func(*servicesv1beta1.InferenceModelSpec){
		"parallel":             func(m *servicesv1beta1.InferenceModelSpec) { m.Parallel = 1 },
		"mtp":                  func(m *servicesv1beta1.InferenceModelSpec) { m.Strata.MTP = true },
		"prefill":              func(m *servicesv1beta1.InferenceModelSpec) { m.Strata.Prefill = 2048 },
		"conversationCacheMiB": func(m *servicesv1beta1.InferenceModelSpec) { m.Strata.ConversationCacheMiB = 3072 },
		"reasoningBudget":      func(m *servicesv1beta1.InferenceModelSpec) { m.ReasoningBudget = new(int32(2000)) },
	} {
		t.Run(name, func(t *testing.T) {
			a := newStrata(t)
			a.editModel(edit)
			a.reconcile(rolloutInProgressReason)
			c := a.deployment().Spec.Template.Spec.Containers[0]
			if len(c.Command) != 6 || c.Command[5] != "serve" {
				t.Errorf("command %q", c.Command)
			}
			env := map[string]string{}
			for _, e := range c.Env {
				env[e.Name] = e.Value
			}
			for _, set := range []string{strataParallelVar, strataMTPVar, "PREFILL", "CONVERSATION_CACHE_MIB"} {
				if env[set] == "" { // the script needs each of them
					t.Errorf("no %s", set)
				}
			}
		})
	}
}

// A budget changes the server's script and one variable, and nothing without it.
func TestStrataReasoningBudget(t *testing.T) {
	a := newStrata(t)
	a.editModel(tuneStrata)
	a.reconcile(rolloutInProgressReason)
	without := a.deployment().Spec.Template.DeepCopy()

	a.editModel(func(m *servicesv1beta1.InferenceModelSpec) { m.ReasoningBudget = new(int32(2000)) })
	a.reconcile(rolloutInProgressReason)
	with := a.deployment().Spec.Template.DeepCopy()
	c := &with.Spec.Containers[0]
	if c.Command[4] != strataBudgetScript || strataBudgetScript == strataScript {
		t.Error("the script does not read the budget")
	}
	i := slices.Index(c.Env, corev1.EnvVar{Name: strataBudgetVar, Value: "2000"})
	if i < 0 {
		t.Fatalf("env %v", c.Env)
	}
	c.Env = slices.Delete(c.Env, i, i+1)
	c.Command[4] = strataScript
	if !equality.Semantic.DeepEqual(with, without) {
		t.Errorf("the rest of the pod changed: %+v", with)
	}

	// The instance's own, and back.
	a.svc.Spec.Parameters[reasoningBudgetParam] = "500"
	a.reconcile(rolloutInProgressReason)
	if got := a.deployment().Spec.Template.Spec.Containers[0].Env; !slices.Contains(got, corev1.EnvVar{Name: strataBudgetVar, Value: "500"}) {
		t.Errorf("env %v", got)
	}
	delete(a.svc.Spec.Parameters, reasoningBudgetParam)
	a.editModel(func(m *servicesv1beta1.InferenceModelSpec) { m.ReasoningBudget = nil })
	a.reconcile(rolloutInProgressReason)
	if got := a.deployment().Spec.Template; !equality.Semantic.DeepEqual(got, *without) {
		t.Errorf("not as it was: %+v", got)
	}
}

// strataImage is as much of the image and of a prepared volume as strata.py reads.
type strataImage struct {
	t      *testing.T
	root   string
	script string
}

const (
	strataBase = `{"exe":"component:strata-q4-lite","args":["--native","/m","--prefill","4096","--vision","--spec","2",
"--max-context","131072"],"args_written":["--prefill"],"state_epoch":1,"drafting":"off","vision":{"exe":"/old/strata-vision","mmproj":"MMPROJ"}}`
	strataMTPDir = "data/hearthrack/mtp-q4_0-rev"
)

func newStrataImage(t *testing.T) *strataImage {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	s := &strataImage{t, t.TempDir(), strataScript}
	s.write("data/install/strata-qwen4-35b-a3b-ud-q4_k_xl.json", strings.Replace(strataBase, "MMPROJ", s.root+"/mmproj", 1))
	s.write("mmproj", "")
	s.write("app/components/shapes/q4_lite/engine/1/strata", "")
	s.write("app/terminal/strata_control/qwen4_family.py", "HF_REVISION, MTP_REPO = 'rev', 'org/repo'\n")
	s.write("app/terminal/data/draft_vocab_fr.bin", "french")
	const tool = `import os, sys
open("calls", "a").write(" ".join([os.path.basename(sys.argv[0]), *sys.argv[1:]]) + "\n")
if os.environ.get("BROKEN") == os.path.basename(sys.argv[0]): sys.exit(5)
`
	s.write("app/terminal/tools/mtp_fetch.py", tool)
	s.write("app/terminal/tools/mtp_pack.py", tool)
	s.write("app/terminal/tools/mtp_rt.py", tool+`out = sys.argv[-1]; os.makedirs(out)
for f in ("dense.bin", "dense.txt", "experts.bin", "experts.txt"): open(out + "/" + f, "w").close()
`)
	s.write("app/terminal/serve/server.py", `import json, os, sys
print(json.dumps({"argv": sys.argv[1:], "key": os.environ["STRATA_API_KEY"], "preset": os.environ["STRATA_NO_PRESET"],
 "cfg": json.load(open(sys.argv[sys.argv.index("--config") + 1]))}))
`)
	return s
}

func (s *strataImage) write(name, body string) { write(s.t, filepath.Join(s.root, name), body) }

func (s *strataImage) run(what string, env ...string) (string, error) {
	s.t.Helper()
	script := strings.NewReplacer(`"/opt/strata"`, strconv.Quote(s.root+"/app"), `"/data"`, strconv.Quote(s.root+"/data"),
		"/dev/termination-log", s.root+"/said", "/tmp/strata.json", s.root+"/strata.json").Replace(s.script)
	cmd := exec.Command("python3", "-c", script, what)
	cmd.Env = append(os.Environ(), append([]string{"FAMILY=qwen4-35b-a3b", "MODEL=UD-Q4_K_XL", "CONTEXT=65536", "VISION=on", "PORT=8080",
		"PARALLEL=2", "MTP=on", "PREFILL=2048", "CONVERSATION_CACHE_MIB=3072", "API_KEY=secret"}, env...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *strataImage) serves(env ...string) (cfg map[string]any) {
	s.t.Helper()
	out, err := s.run("serve", env...)
	var got struct {
		Argv        []string
		Key, Preset string
		Cfg         map[string]any
	}
	if err != nil || json.Unmarshal([]byte(out), &got) != nil {
		s.t.Fatalf("%v: %s", err, out)
	}
	if want := "--engine strata --config " + s.root + "/strata.json --host 0.0.0.0 --port 8080"; strings.Join(got.Argv, " ") != want ||
		got.Key != "secret" || got.Preset != "1" {
		s.t.Errorf("started as %+v", got)
	}
	if got.Cfg["exe"] != s.root+"/app/components/shapes/q4_lite/engine/1/strata" {
		s.t.Errorf("engine %v", got.Cfg["exe"])
	}
	return got.Cfg
}

// refuses has the script fail, and say why where the status reads it.
func (s *strataImage) refuses(what, why string, env ...string) {
	s.t.Helper()
	out, err := s.run(what, env...)
	said, _ := os.ReadFile(filepath.Join(s.root, "said"))
	if err == nil || !strings.Contains(string(said), why) {
		s.t.Errorf("%v, said %q: %s", err, said, out)
	}
}

func argsOf(cfg map[string]any) string { return strings.Trim(fmt.Sprint(cfg["args"]), "[]") }

func TestStrataScriptServes(t *testing.T) {
	s := newStrataImage(t)
	s.refuses("serve", "MTP is not prepared")
	if out, err := s.run("prepare"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	cfg := s.serves()
	if got, want := argsOf(cfg), "--native /m --prefill 2048 --vision --spec 2 --max-context 65536 "+
		"--conversation-cache-mib 3072 --conversation-cache-min-tokens 1024 --batch-mtp"; got != want {
		t.Errorf("args %s", got)
	}
	for name, want := range map[string]any{"parallel": 2.0, "drafting": "mtp", "qwen4_mtp": filepath.Join(s.root, strataMTPDir),
		"qwen4_mtp_mode": "on", "qwen4_mtp_spec": 3.0, "args_written": nil, "state_epoch": nil} {
		if cfg[name] != want {
			t.Errorf("%s: %v", name, cfg[name])
		}
	}
	if got := cfg["vision"].(map[string]any)["exe"]; got != s.root+"/app/components/shapes/q4_lite/engine/1/strata-vision" {
		t.Errorf("vision by %v", got)
	}
	if got := argsOf(s.serves("PARALLEL=1")); strings.Contains(got, "--batch-mtp") {
		t.Errorf("one request: %s", got)
	}

	cfg = s.serves("MTP=off", "VISION=off", "PREFILL=0", "CONVERSATION_CACHE_MIB=0")
	if got, want := argsOf(cfg), "--native /m --prefill 4096 --spec 2 --max-context 65536"; got != want {
		t.Errorf("args %s", got)
	}
	if cfg["vision"] != nil || cfg["qwen4_mtp"] != nil || cfg["drafting"] != "off" {
		t.Errorf("got %v", cfg)
	}
	if _, set := cfg["reasoning_budget_tokens"]; set {
		t.Errorf("a budget nobody asked for: %v", cfg)
	}
	s.script = strataBudgetScript
	with := s.serves("MTP=off", "VISION=off", "PREFILL=0", "CONVERSATION_CACHE_MIB=0", "REASONING_BUDGET=2000")
	if with["reasoning_budget_tokens"] != 2000.0 { // a number: Strata does not start with text
		t.Errorf("budget %v", with["reasoning_budget_tokens"])
	}
	if delete(with, "reasoning_budget_tokens"); !equality.Semantic.DeepEqual(with, cfg) {
		t.Errorf("a budget changes the rest: %v", with)
	}
	// Strata's own settings are as they were, for a return to its launcher.
	if got, _ := os.ReadFile(filepath.Join(s.root, "data/install/strata-qwen4-35b-a3b-ud-q4_k_xl.json")); string(got) != strings.Replace(strataBase, "MMPROJ", s.root+"/mmproj", 1) {
		t.Errorf("the volume's settings were written: %s", got)
	}
}

func TestStrataScriptSaysWhatIsMissing(t *testing.T) {
	s := newStrataImage(t)
	s.refuses("serve", "not on this volume yet", "MODEL=UD-IQ4_XS")
	s.write("app/components/shapes/q4_lite/engine/2/strata", "")
	s.refuses("serve", "2 engines")
	s = newStrataImage(t)
	s.write("data/install/strata-qwen4-35b-a3b-ud-q4_k_xl.json", `{"args":[]}`)
	s.refuses("serve", "without vision")
	s = newStrataImage(t)
	if err := os.Remove(filepath.Join(s.root, "mmproj")); err != nil {
		t.Fatal(err)
	}
	s.refuses("serve", "vision needs")
}

func TestStrataScriptPreparesMTPOnce(t *testing.T) {
	s := newStrataImage(t)
	s.refuses("prepare", "mtp_rt.py exited with code 5", "BROKEN=mtp_rt.py")
	if _, err := os.Stat(filepath.Join(s.root, strataMTPDir)); err == nil {
		t.Fatal("half of it is there as if it were whole")
	}
	calls := filepath.Join(s.root, "app/terminal/calls")
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out, err := s.run("prepare"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	got, _ := os.ReadFile(calls)
	work := filepath.Join(s.root, strataMTPDir) + ".work"
	if want := "mtp_fetch.py fetch --out " + work + " --repo https://huggingface.co/org/repo/resolve/rev/\n" +
		"mtp_pack.py --src " + work + " --experts q4_0 --out " + work + "/mtp.gguf\n" +
		"mtp_rt.py --gguf " + work + "/mtp.gguf --out " + work + "/made\n"; string(got) != want {
		t.Errorf("ran:\n%s", got)
	}
	if got, _ := os.ReadFile(filepath.Join(s.root, strataMTPDir, "draft_vocab.bin")); string(got) != "french" {
		t.Errorf("vocabulary %q", got)
	}
	if _, err := os.Stat(work); err == nil {
		t.Error("what it was made from is left on the volume")
	}
}

// A decision model has no /completion: its trial goes to /v1/systemone, and only for it.
func TestADecisionModelIsTriedOnSystemOne(t *testing.T) {
	for _, decision := range []bool{true, false} {
		extra := &servicesv1beta1.InferenceModel{
			ObjectMeta: metav1.ObjectMeta{Name: "laya"},
			Spec: servicesv1beta1.InferenceModelSpec{WeightsMiB: 500, Layers: 22, KVHeads: 12, HeadDim: 64,
				HFRepo: "example/laya-GGUF:Q8_0", Decision: decision},
		}
		a := newPlacement(t, extra)
		a.svc.Spec.Parameters["model"] = "laya"
		var asked string
		a.p.ask = func(context.Context, string, string) error { asked += "completion "; return nil }
		a.p.askDecision = func(context.Context, string, string) error { asked += "systemone "; return nil }
		a.reconcile(rolloutInProgressReason)
		a.serve()
		a.reconcile("Provisioned")
		want := map[bool]string{true: "systemone ", false: "completion "}[decision]
		if asked != want {
			t.Fatalf("decision=%v: tried %q, want %q", decision, asked, want)
		}
	}
}
