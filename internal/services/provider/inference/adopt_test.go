package inference

import (
	"bytes"
	"context"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	servicesv1beta1 "github.com/Plume-Labs/frame/api/services/v1beta1"
)

// adoption is a hand-made server, and the sample that describes it.
type adoption struct {
	t      *testing.T
	p      *Provider
	c      client.Client
	svc    *servicesv1beta1.FrameService
	writes []string
}

func load(t *testing.T, s *runtime.Scheme, path string) []client.Object {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	docs := bytes.Split(raw, []byte("\n---\n"))
	out := make([]client.Object, 0, len(docs))
	for _, doc := range docs {
		o, _, err := serializer.NewCodecFactory(s).UniversalDeserializer().Decode(doc, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, o.(client.Object))
	}
	return out
}

func newAdoption(t *testing.T, edit func(d *appsv1.Deployment, svc *servicesv1beta1.FrameService, m *servicesv1beta1.InferenceModel)) *adoption {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, servicesv1beta1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	live := load(t, s, "testdata/hand-made.yaml")
	sample := load(t, s, "../../../../config/samples/services_v1beta1_frameservice_adopted.yaml")
	a := &adoption{t: t, svc: sample[0].(*servicesv1beta1.FrameService)}
	a.svc.UID = "uid-1"
	if edit != nil {
		edit(live[0].(*appsv1.Deployment), a.svc, sample[1].(*servicesv1beta1.InferenceModel))
	}
	wrote := func(verb string, o client.Object) { a.writes = append(a.writes, verb+" "+o.GetName()) }
	a.c = fake.NewClientBuilder().WithScheme(s).WithObjects(append(live, sample[1])...).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			wrote("create", o)
			return w.Create(ctx, o, opts...)
		},
		Update: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
			wrote("update", o)
			return w.Update(ctx, o, opts...)
		},
		Patch: func(ctx context.Context, w client.WithWatch, o client.Object, p client.Patch, opts ...client.PatchOption) error {
			wrote("patch", o)
			return w.Patch(ctx, o, p, opts...)
		},
		Delete: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
			wrote("delete", o)
			return w.Delete(ctx, o, opts...)
		},
	}).Build()
	a.p = New(7680, a.c, a.c)
	return a
}

func (a *adoption) deployment() *appsv1.Deployment {
	a.t.Helper()
	var d appsv1.Deployment
	if err := a.c.Get(context.Background(), client.ObjectKeyFromObject(a.svc), &d); err != nil {
		a.t.Fatal(err)
	}
	return &d
}

// reconcile runs one pass and checks its reason.
func (a *adoption) reconcile(reason string) string {
	a.t.Helper()
	a.writes = nil
	r, err := a.p.Reconcile(context.Background(), a.svc)
	if err != nil {
		a.t.Fatal(err)
	}
	if r.Reason != reason {
		a.t.Fatalf("reason %q (%s), want %q", r.Reason, r.Message, reason)
	}
	if len(r.Provisioned) > 0 {
		a.t.Fatalf("reported %v as provisioned: deletionPolicy Delete would remove it", r.Provisioned)
	}
	return r.Message
}

func (a *adoption) wantWrites(want ...string) {
	a.t.Helper()
	if !slices.Equal(a.writes, want) {
		a.t.Fatalf("wrote %v, want %v", a.writes, want)
	}
}

func TestTheSampleRendersTheHandMadeServerArgumentByArgument(t *testing.T) {
	a := newAdoption(t, nil)
	m, err := a.p.lookup("example-moe")
	if err != nil {
		t.Fatal(err)
	}
	has := parseArgs(a.deployment().Spec.Template.Spec.Containers[0].Args)
	renders := parseArgs(serverArgs("example-moe", m, m.ContextLength))
	for _, flag := range slices.Sorted(maps.Keys(has)) {
		if got, ok := renders[flag]; !ok || !slices.Equal(got, has[flag]) {
			t.Errorf("%s: the server has %q, the sample renders %q (set: %t)", flag, has[flag], got, ok)
		}
	}
	for flag := range renders {
		if _, ok := has[flag]; !ok {
			t.Errorf("%s is rendered, and the server does not have it", flag)
		}
	}
}

func TestAdoptionOnlyAnnotatesAServerTheModelDescribes(t *testing.T) {
	a := newAdoption(t, nil)
	before := a.deployment()
	a.reconcile("Adopted")
	a.wantWrites("update chat")
	after := a.deployment()
	if !reflect.DeepEqual(before.Spec, after.Spec) || !reflect.DeepEqual(before.Labels, after.Labels) {
		t.Fatal("the Deployment's spec or labels moved: the server would restart")
	}
	if len(after.OwnerReferences) > 0 {
		t.Fatalf("owner references %v would collect the server with the FrameService", after.OwnerReferences)
	}
	a.reconcile("Adopted")
	a.wantWrites()

	b, err := a.p.Bind(context.Background(), a.svc)
	if err != nil || !b.None || b.Endpoint != "http://chat.models.svc.cluster.local:8080" {
		t.Fatalf("bound as %+v, %v", b, err)
	}
}

func TestAnAdoptedServerFollowsItsModel(t *testing.T) {
	a := newAdoption(t, nil)
	a.reconcile("Adopted")
	var m servicesv1beta1.InferenceModel
	if err := a.c.Get(context.Background(), client.ObjectKey{Name: "example-moe"}, &m); err != nil {
		t.Fatal(err)
	}
	m.Spec.UBatchSize = 256
	if err := a.c.Update(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	before := a.deployment()
	a.reconcile("Adopted")
	a.wantWrites("update chat")
	after := a.deployment()
	if got := parseArgs(after.Spec.Template.Spec.Containers[0].Args)["--ubatch-size"]; !slices.Equal(got, []string{"256"}) {
		t.Fatalf("-ub is %q", got)
	}
	after.Spec.Template.Spec.Containers[0].Args = before.Spec.Template.Spec.Containers[0].Args
	if !reflect.DeepEqual(before.Spec, after.Spec) {
		t.Fatal("more than the arguments moved")
	}
}

func TestAdoptionIsRefusedWithoutWriting(t *testing.T) {
	type edit = func(*appsv1.Deployment, *servicesv1beta1.FrameService, *servicesv1beta1.InferenceModel)
	pod := func(f func(*corev1.PodSpec)) edit {
		return func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
			f(&d.Spec.Template.Spec)
		}
	}
	for name, tc := range map[string]struct {
		edit    edit
		reason  string
		message string
	}{
		"owner reference": {func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
			d.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Operator", Name: "other", UID: "x"}}
		}, "OwnedElsewhere", "Operator other"},
		"another tool": {func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
			d.Labels["app.kubernetes.io/managed-by"] = "Helm"
		}, "OwnedElsewhere", "Helm"},
		"argument": {pod(func(s *corev1.PodSpec) { s.Containers[0].Args[len(s.Containers[0].Args)-1] = "0.1" }),
			"TemplateDiffers", "--min-p"},
		"image": {pod(func(s *corev1.PodSpec) { s.Containers[0].Image = "example.com/other" }), "TemplateDiffers", "image"},
		"one change of two accepted": {func(d *appsv1.Deployment, svc *servicesv1beta1.FrameService, m *servicesv1beta1.InferenceModel) {
			svc.Spec.Parameters[acceptChangesParam] = "image"
			d.Spec.Template.Spec.Containers[0].Image = "example.com/other"
			m.Spec.UBatchSize = 256
		}, "TemplateDiffers", "--ubatch-size"},
		"adopted by a FrameService since recreated": {func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, m *servicesv1beta1.InferenceModel) {
			d.Annotations = map[string]string{adoptedByAnnotation: "uid-0"}
			m.Spec.UBatchSize = 256
		}, "TemplateDiffers", "--ubatch-size"},
		"sidecar": {pod(func(s *corev1.PodSpec) {
			s.Containers = append(s.Containers, corev1.Container{Name: "other"})
		}), "NotAdoptable", "one container"},
		"another claim": {pod(func(s *corev1.PodSpec) { s.Volumes[0].PersistentVolumeClaim.ClaimName = "other" }),
			"NotAdoptable", "chat-models"},
		"no cache variable": {pod(func(s *corev1.PodSpec) { s.Containers[0].Env = nil }), "NotAdoptable", "LLAMA_CACHE"},
		"command":           {pod(func(s *corev1.PodSpec) { s.Containers[0].Command = []string{"sh"} }), "NotAdoptable", "command"},
		"rolling update": {func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
			d.Spec.Strategy.Type = appsv1.RollingUpdateDeploymentStrategyType
		}, "NotAdoptable", "Recreate"},
		"unselected by the Service": {func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
			d.Spec.Template.Labels = map[string]string{"app": "other"}
		}, "NotAdoptable", "Service"},
		"no claim": {func(_ *appsv1.Deployment, svc *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
			svc.Spec.Parameters["modelCache"] = "absent"
		}, "ModelCacheMissing", "absent"},
		"no Deployment": {func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
			d.Name = "other"
		}, "NothingToAdopt", "models/chat"},
		// Without adopt, a pass would add a second container asking for a second GPU.
		"not asked to adopt": {func(_ *appsv1.Deployment, svc *servicesv1beta1.FrameService, m *servicesv1beta1.InferenceModel) {
			delete(svc.Spec.Parameters, adoptParam)
			m.Spec.HFRepo = ""
		}, "ForeignContainers", "parameters.adopt"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAdoption(t, tc.edit)
			if msg := a.reconcile(tc.reason); !strings.Contains(msg, tc.message) {
				t.Errorf("message %q does not mention %q", msg, tc.message)
			}
			a.wantWrites()
		})
	}
}

func TestAcceptedChangesAreApplied(t *testing.T) {
	a := newAdoption(t, func(d *appsv1.Deployment, svc *servicesv1beta1.FrameService, m *servicesv1beta1.InferenceModel) {
		svc.Spec.Parameters[acceptChangesParam] = "image,-ub"
		d.Spec.Template.Spec.Containers[0].Image = "example.com/other"
		m.Spec.UBatchSize = 256
	})
	a.reconcile("Adopted")
	if c := a.deployment().Spec.Template.Spec.Containers[0]; c.Image == "example.com/other" ||
		!slices.Equal(parseArgs(c.Args)["--ubatch-size"], []string{"256"}) {
		t.Fatalf("not applied: %s %v", c.Image, c.Args)
	}
}

func TestPausingHandsTheServerBack(t *testing.T) {
	a := newAdoption(t, nil)
	before := a.deployment()
	a.reconcile("Adopted")

	a.svc.Spec.Parameters[adoptParam] = adoptPaused
	// Whatever happened to the catalog.
	a.svc.Spec.Parameters["model"] = "deleted"
	if _, err := a.p.Size(map[string]string{"model": "deleted", adoptParam: adoptPaused}); err != nil {
		t.Fatal(err)
	}
	a.reconcile("Paused")
	after := a.deployment()
	if !reflect.DeepEqual(before.Spec, after.Spec) || len(after.Annotations) > 0 {
		t.Fatalf("not handed back as it was: %v", after.Annotations)
	}

	// What is changed by hand meanwhile stays, and is checked again on resuming.
	after.Spec.Template.Spec.Containers[0].Image = "example.com/mine"
	if err := a.c.Update(context.Background(), after); err != nil {
		t.Fatal(err)
	}
	a.reconcile("Paused")
	a.wantWrites()
	a.svc.Spec.Parameters["model"] = "example-moe"
	a.svc.Spec.Parameters[adoptParam] = "true"
	a.reconcile("TemplateDiffers")
	a.wantWrites()
}

func TestAStoppedServerStaysStopped(t *testing.T) {
	a := newAdoption(t, func(d *appsv1.Deployment, _ *servicesv1beta1.FrameService, _ *servicesv1beta1.InferenceModel) {
		d.Spec.Replicas = new(int32)
	})
	a.reconcile("Stopped")
	if r := a.deployment().Spec.Replicas; *r != 0 {
		t.Fatalf("scaled to %d", *r)
	}
}

func TestHFRepoNeedsAdoption(t *testing.T) {
	a := newAdoption(t, nil)
	if _, err := a.p.Size(map[string]string{"model": "example-moe"}); err == nil || !strings.Contains(err.Error(), "hfRepo") {
		t.Fatalf("got %v", err)
	}
	if _, err := a.p.Size(map[string]string{"model": "example-moe", adoptParam: "true"}); err != nil {
		t.Fatal(err)
	}
}

func TestExtraArgsAdmitOnlyListedFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--api-key", "x"}, {"--host", "0.0.0.0"}, {"--port", "1"}, {"-m", "/etc/passwd"}, {"--rpc", "a:1"},
		{"--slot-save-path", "/models"}, {"stray"}, {"--jinja", "x"}, {"--temp"}, {"--temp", "1", "2"},
		{"--temp", "$(LLAMA_API_KEY)"}, {"-ot", "a=CPU;b"}, {"-ngl", "-1"}, {"--temp=1"},
	} {
		if err := ValidateModel(servicesv1beta1.InferenceModelSpec{ExtraArgs: args}); err == nil {
			t.Errorf("%v admitted", args)
		}
	}
	if err := ValidateModel(servicesv1beta1.InferenceModelSpec{CPUMoELayers: 1, ExtraArgs: []string{"-cmoe"}}); err == nil {
		t.Error("-cmoe admitted beside cpuMoELayers")
	}
	// A model that got past admission is refused before it reaches a pod.
	a := newAdoption(t, func(_ *appsv1.Deployment, _ *servicesv1beta1.FrameService, m *servicesv1beta1.InferenceModel) {
		m.Spec.ExtraArgs = append(m.Spec.ExtraArgs, "--api-key", "x")
	})
	if _, err := a.p.Reconcile(context.Background(), a.svc); err == nil {
		t.Error("reconciled")
	}
	a.wantWrites()
}

func TestAProjectorIsReadFromTheCache(t *testing.T) {
	m := model{MMProj: "mmproj.gguf"}
	if args := parseArgs(serverArgs("x", m, 1)); !slices.Equal(args["--mmproj"], []string{"/models/mmproj.gguf"}) ||
		!slices.Equal(args["--model"], []string{"/models/x.gguf"}) {
		t.Fatalf("%v", args)
	}
}
