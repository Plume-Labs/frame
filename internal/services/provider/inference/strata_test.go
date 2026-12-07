package inference

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	framev1beta1 "github.com/Plume-Labs/frame/api/frame/v1beta1"
	servicesv1beta1 "github.com/Plume-Labs/frame/api/services/v1beta1"
	"github.com/Plume-Labs/frame/internal/services/provider"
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
  name: strata
  ports:
  - containerPort: 8080
  readinessProbe:
    httpGet:
      path: /health
      port: 8080
      scheme: HTTP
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
  frame.plume-labs.io/service-class: LOW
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
	d.Spec.Template.Spec.Containers[0].Resources.Requests[gpuResource] = d.Spec.Template.Spec.Containers[0].Resources.Limits[gpuResource]
	if err := a.c.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	a.reconcile(rolloutInProgressReason)
	if got := a.deployment().ResourceVersion; got != d.ResourceVersion {
		t.Fatal("a second pass wrote the Deployment")
	}

	a.svc.Spec.Parameters[imagesParam] = "false"
	a.reconcile(rolloutInProgressReason)
	if got := a.deployment().Spec.Template.Spec.Containers[0].Env[6].Value; got != "off" {
		t.Fatalf("VISION=%s", got)
	}
}

func TestStrataRefusesWhatItDoesNotHave(t *testing.T) {
	for _, param := range []string{adoptParam, placementParam, parallelParam, reasoningBudgetParam} {
		a := newStrata(t)
		a.svc.Spec.Parameters[param] = "1"
		wantRefusal(t, a.admit(), "no parameters."+param)
	}
	a := newStrata(t)
	delete(a.svc.Spec.Parameters, "modelCache")
	wantRefusal(t, a.admit(), "parameters.modelCache")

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
	other := func(params map[string]framev1beta1.ParameterValue) func(*placement) error {
		return func(a *placement) error {
			return a.c.Create(ctx, &servicesv1beta1.FrameService{
				ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "added"},
				Spec:       servicesv1beta1.FrameServiceSpec{Type: "inference", Parameters: params},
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
		"another FrameService's":  {other(map[string]framev1beta1.ParameterValue{"model": "local", "modelCache": "big-data"}), reasonVolumeNotDedicated},
		"an adopted one's":        {other(map[string]framev1beta1.ParameterValue{"modelCache": "big-data", adoptParam: yes}), reasonVolumeNotDedicated},
		"another pod's":           {pod("x", corev1.PodRunning), reasonVolumeNotDedicated},
		"another, on another one": {other(map[string]framev1beta1.ParameterValue{"model": "local"}), rolloutInProgressReason},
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
		set := func(model string) { a.svc.Spec.Parameters["model"] = framev1beta1.ParameterValue(model) }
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
		{askStrata, `POST http://192.0.2.1:8080/v1/chat/completions Bearer k {"messages":[{"role":"user","content":"Hello"}],"max_tokens":1}`},
	} {
		if err := c.ask(context.Background(), "192.0.2.1", "k"); err != nil || got != c.want {
			t.Fatalf("got %s, %v", got, err)
		}
	}
}
