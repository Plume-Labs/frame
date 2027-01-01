package inference

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

func resources(cpu, memory, gpu string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for k, v := range map[corev1.ResourceName]string{corev1.ResourceCPU: cpu, corev1.ResourceMemory: memory, gpuResource: gpu} {
		if v != "" {
			out[k] = resource.MustParse(v)
		}
	}
	return out
}

// placement is a node with a chat model on its card, and a new model beside it.
type placement struct {
	t   *testing.T
	p   *Provider
	c   client.Client
	svc *servicesv1beta1.HearthService
}

func newPlacement(t *testing.T, extra ...client.Object) *placement {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme, appsv1.AddToScheme, batchv1.AddToScheme, servicesv1beta1.AddToScheme,
	} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "added", UID: "uid-2"},
		Spec: servicesv1beta1.HearthServiceSpec{Type: "inference", ServiceClass: "LOW", Parameters: map[string]hearthrackv1beta1.ParameterValue{
			"model": "small", placementParam: placementCPU,
		}},
	}
	objects := append([]client.Object{
		svc.DeepCopy(),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "added", Labels: map[string]string{modelsNamespaceLabel: "true"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "chat"}},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node", Labels: map[string]string{serviceClassLabel: "LOW"}},
			Status:     corev1.NodeStatus{Allocatable: resources("36", "80Gi", "1")},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "chat-0", Namespace: "chat", Labels: map[string]string{"app": "helper"}},
			Spec: corev1.PodSpec{NodeName: "node", Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
				Requests: resources("8", "32Gi", ""), Limits: resources("16", "", "1"),
			}}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		entry("small", servicesv1beta1.InferenceModelSpec{
			WeightsMiB: 4000, Layers: 32, KVHeads: 8, HeadDim: 128, HFRepo: "example/small-GGUF:Q4_K_M",
		}),
		entry("moe", servicesv1beta1.InferenceModelSpec{
			WeightsMiB: 4000, Layers: 32, KVHeads: 8, HeadDim: 128, HFRepo: "example/moe-GGUF:Q4_K_M",
			CPUMoELayers: 32, HostMemoryMiB: 20000,
		}),
		entry("local", servicesv1beta1.InferenceModelSpec{WeightsMiB: 4000, Layers: 32, KVHeads: 8, HeadDim: 128}),
	}, extra...)
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(svc).WithObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{List: listByFields}).Build()
	p := New(7680, c, c)
	p.ask = func(context.Context, string, string) error { return nil }
	return &placement{t, p, c, svc}
}

// listByFields applies a pod field selector as the apiserver does: the fake client knows
// no "!=".
func listByFields(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
	o := (&client.ListOptions{}).ApplyOptions(opts)
	pods, ok := list.(*corev1.PodList)
	if !ok || o.FieldSelector == nil {
		return c.List(ctx, list, opts...)
	}
	selector := o.FieldSelector
	o.FieldSelector = nil
	if err := c.List(ctx, pods, o); err != nil {
		return err
	}
	pods.Items = slices.DeleteFunc(pods.Items, func(pod corev1.Pod) bool {
		return !selector.Matches(fields.Set{"spec.nodeName": pod.Spec.NodeName, "status.phase": string(pod.Status.Phase)})
	})
	return nil
}

func usage(cpu, memory string) client.Object {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "metrics.k8s.io/v1beta1", "kind": "NodeMetrics", "metadata": map[string]any{"name": "node"},
		"usage": map[string]any{"cpu": cpu, "memory": memory},
	}}
}

func podUsage(namespace, name, cpu, memory string) client.Object {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "metrics.k8s.io/v1beta1", "kind": "PodMetrics", "metadata": map[string]any{"namespace": namespace, "name": name},
		"containers": []any{map[string]any{"usage": map[string]any{"cpu": cpu, "memory": memory}}},
	}}
}

func (a *placement) admit() error {
	sizing, err := a.p.Size(provider.Params(a.svc.Spec.Parameters))
	if err != nil {
		return err
	}
	return a.p.Admit(context.Background(), a.svc, sizing)
}

// store has the API server hold the instance as it is here.
func (a *placement) store(ro *servicesv1beta1.Rollout) error {
	var svc servicesv1beta1.HearthService
	if err := a.c.Get(context.Background(), client.ObjectKeyFromObject(a.svc), &svc); err != nil {
		return err
	}
	svc.Spec = a.svc.Spec
	if err := a.c.Update(context.Background(), &svc); err != nil {
		return err
	}
	svc.Status.Rollout = ro
	return a.c.Status().Update(context.Background(), &svc)
}

func (a *placement) age(d time.Duration) {
	(&rollout{adoption: &adoption{p: a.p, svc: a.svc}}).age(d)
}

func (a *placement) reconcile(reason string) {
	a.t.Helper()
	got, err := a.p.Reconcile(context.Background(), a.svc)
	if err != nil || got.Reason != reason {
		a.t.Fatalf("got %+v, %v, want %s", got, err, reason)
	}
}

func (a *placement) deployment() *appsv1.Deployment {
	a.t.Helper()
	var d appsv1.Deployment
	if err := a.c.Get(context.Background(), client.ObjectKey{Namespace: "added", Name: "helper"}, &d); err != nil {
		a.t.Fatal(err)
	}
	return &d
}

func wantRefusal(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatalf("got %v, want %q", err, text)
	}
}

func TestANewModelIsHeldToWhatTheNodeHasLeft(t *testing.T) {
	if err := newPlacement(t).admit(); err != nil {
		t.Fatal(err)
	}
	set := func(k, v string) func(*placement) {
		return func(a *placement) { a.svc.Spec.Parameters[k] = hearthrackv1beta1.ParameterValue(v) }
	}
	for name, c := range map[string]struct {
		edit  func(*placement)
		extra []client.Object
		want  string
	}{
		"another namespace":       {edit: func(a *placement) { a.svc.Namespace = "chat" }, want: "not set aside"},
		"no such class":           {edit: func(a *placement) { a.svc.Spec.ServiceClass = "HIGH" }, want: "no node of service class HIGH"},
		"a name no Service takes": {edit: func(a *placement) { a.svc.Name = "3b.model" }, want: "metadata.name"},
		// The chat's 16 threads are its own even while it is idle: 20 of 36 are left.
		"the chat's threads": {edit: set(threadsParam, "21"), want: "needs 21 of cpu and node node has 20000m"},
		"memory reserved":    {edit: set("model", "moe"), extra: []client.Object{&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "y"}, Spec: corev1.PodSpec{NodeName: "node", Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{Requests: resources("", "16Gi", "")}}}}}}, want: "of memory and node node has 24576Mi"},
		// 66Gi in use, 2 more the chat reserves, and 8 of margin.
		"memory in use": {extra: []client.Object{usage("1", "66Gi"), podUsage("chat", "chat-0", "1", "30Gi")}, want: "node node has 4096Mi left"},
		// 31 in use, and the 2 the chat is not using.
		"threads in use": {extra: []client.Object{usage("31", "1Gi"), podUsage("chat", "chat-0", "14", "1Gi")}, want: "node node has 3000m left"},
		// Pod readings without the node's are no reason to count a pod for less.
		"half the readings": {edit: set(threadsParam, "21"), extra: []client.Object{podUsage("chat", "chat-0", "14", "1Gi")}, want: "has 20000m"},
		"the card":          {edit: set(placementParam, "gpu"), want: "cannot be added on the card"},
		"another's weights": {edit: set("model", "local"), want: "hfRepo"},
		"another's cache":   {edit: set("modelCache", "theirs"), want: "modelCache"},
		"an adopted server": {edit: set(adoptParam, "true"), want: "placement"},
		"an absurd context": {edit: set("contextLength", "99999999999"), want: "contextLength"},
		"a cordoned machine": {extra: nil, edit: func(a *placement) {
			var n corev1.Node
			_ = a.c.Get(context.Background(), client.ObjectKey{Name: "node"}, &n)
			n.Spec.Unschedulable = true
			_ = a.c.Update(context.Background(), &n)
		}, want: "no node of service class"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newPlacement(t, c.extra...)
			if c.edit != nil {
				c.edit(a)
			}
			if name == "an adopted server" {
				// Its model needs an image first.
				wantRefusal(t, validatePlacement(provider.Params(a.svc.Spec.Parameters), model{HFRepo: "a/b"}), c.want)
				return
			}
			wantRefusal(t, a.admit(), c.want)
		})
	}
}

func TestAnInstanceMakesRoomForItself(t *testing.T) {
	own := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "helper-0", Namespace: "added", Labels: map[string]string{"app": "helper"}},
		Spec: corev1.PodSpec{NodeName: "node", Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
			Requests: resources("100m", "20Gi", ""), Limits: resources("18", "20Gi", ""),
		}}}},
	}
	a := newPlacement(t, own, usage("30", "60Gi"), podUsage("added", "helper-0", "12", "19Gi"), podUsage("chat", "chat-0", "16", "32Gi"))
	a.svc.Spec.Parameters[threadsParam] = "18"
	if err := a.admit(); err != nil {
		t.Fatal(err)
	}
	// And only for itself.
	a.svc.Name = "other"
	wantRefusal(t, a.admit(), "needs")
}

func TestTwoModelsAreNotPromisedTheSameRoom(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		first func(*placement) error
		ok    bool
	}{
		"just admitted": {first: (*placement).admit},
		"only asked": {ok: true, first: func(a *placement) error {
			sizing, _ := a.p.Size(provider.Params(a.svc.Spec.Parameters))
			return a.p.Admit(admission.NewContextWithRequest(ctx, admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{DryRun: new(true)},
			}), a.svc, sizing)
		}},
		"admitted long ago, and no pod yet": {first: func(a *placement) error { return a.store(nil) }},
		"stopped": {ok: true, first: func(a *placement) error {
			return a.store(&servicesv1beta1.Rollout{Failed: &servicesv1beta1.RolloutAttempt{Settings: "x"}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newPlacement(t)
			a.svc.Spec.Parameters[threadsParam] = "18"
			if err := c.first(a); err != nil {
				t.Fatal(err)
			}
			a.svc = a.svc.DeepCopy()
			a.svc.Name = "second"
			a.svc.Spec.Parameters[threadsParam] = "10"
			err := a.admit()
			if c.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantRefusal(t, err, "node node has 2000m left")
		})
	}
}

func TestUnreadableUseIsARefusal(t *testing.T) {
	a := newPlacement(t)
	a.p.apiReader = failingMetrics{a.c}
	wantRefusal(t, a.admit(), "reading what node node uses")
}

type failingMetrics struct{ client.Reader }

func (f failingMetrics) Get(ctx context.Context, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	if _, ok := o.(*unstructured.Unstructured); ok {
		return errors.New("timed out")
	}
	return f.Reader.Get(ctx, k, o, opts...)
}

func TestOnTheCPUAModelTakesNothingOfTheCard(t *testing.T) {
	a := newPlacement(t)
	a.svc.Spec.Parameters["model"] = "moe"
	sizing, err := a.p.Size(provider.Params(a.svc.Spec.Parameters))
	if err != nil {
		t.Fatal(err)
	}
	// 24000 of weights, experts included, a tenth, 512 of cache, 1024 of buffers.
	if sizing != (provider.Sizing{GPU: "0", GPUMemory: "0Mi", CPU: "4", Memory: "27936Mi"}) {
		t.Fatalf("got %+v", sizing)
	}
	if err := a.admit(); err != nil {
		t.Fatal(err)
	}
	a.reconcile("RolloutInProgress")
	pod := a.deployment().Spec.Template.Spec
	c := pod.Containers[0]
	for _, list := range []corev1.ResourceList{c.Resources.Limits, c.Resources.Requests} {
		if _, set := list[gpuResource]; set {
			t.Fatalf("asks for a card: %+v", c.Resources)
		}
	}
	if !slices.Equal(c.Args[len(c.Args)-len(cpuOnlyArgs):], cpuOnlyArgs) || slices.Contains(c.Args, "--n-cpu-moe") ||
		!slices.Contains(c.Args, "--threads") {
		t.Fatalf("args %q", c.Args)
	}
	for _, e := range cpuOnlyEnv {
		if !slices.Contains(c.Env, e) {
			t.Fatalf("the card shows: %v", c.Env)
		}
	}
}

func TestANewModelCannotStarveTheOthers(t *testing.T) {
	a := newPlacement(t)
	a.svc.Spec.ServiceClass = "LOW"
	a.reconcile("RolloutInProgress")
	pod := a.deployment().Spec.Template.Spec
	if pod.PriorityClassName != "" {
		t.Fatalf("may evict what serves: %s", pod.PriorityClassName)
	}
	r := pod.Containers[0].Resources
	if r.Requests.Cpu().String() != cpuRequest || r.Limits.Cpu().String() != "4" {
		t.Fatalf("its share of the CPU is %s, of %s", r.Requests.Cpu(), r.Limits.Cpu())
	}
	// Out of memory, the node stops the pod furthest over its request first.
	if r.Requests.Memory().String() != memoryRequest || r.Limits.Memory().Value() < 4000*bytesPerMiB {
		t.Fatalf("memory %s, of %s", r.Requests.Memory(), r.Limits.Memory())
	}
	if p := pod.Containers[0].ReadinessProbe; p == nil || p.HTTPGet == nil || p.HTTPGet.Path != "/health" {
		t.Fatal("ready before it has downloaded anything")
	}
}

func TestANewModelDownloadsToItsOwnVolume(t *testing.T) {
	a := newPlacement(t)
	a.reconcile("RolloutInProgress")
	ctx, key := context.Background(), client.ObjectKey{Namespace: "added", Name: "helper-models"}
	var pvc corev1.PersistentVolumeClaim
	if err := a.c.Get(ctx, key, &pvc); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(&pvc, a.svc) {
		t.Fatal("would outlive the instance")
	}
	pod := a.deployment().Spec.Template.Spec
	if v := pod.Volumes[0].PersistentVolumeClaim; v.ClaimName != key.Name || v.ReadOnly || pod.Containers[0].VolumeMounts[0].ReadOnly {
		t.Fatalf("volume %+v", v)
	}
	if g := pod.SecurityContext.FSGroup; g == nil || *g != runAsUser {
		t.Fatal("cannot write to a new volume, which is root's")
	}
	// A larger model asks for a larger volume.
	a.svc.Spec.Parameters["model"] = "moe"
	a.reconcile("RolloutInProgress")
	if err := a.c.Get(ctx, key, &pvc); err != nil || pvc.Spec.Resources.Requests.Storage().String() != "49024Mi" {
		t.Fatalf("%s, %v", pvc.Spec.Resources.Requests.Storage(), err)
	}

	// Deleting this one deletes the volume: nobody else may serve from it.
	other := a.svc.DeepCopy()
	other.Name, other.UID = "legacy", "uid-3"
	other.Spec.Parameters = map[string]hearthrackv1beta1.ParameterValue{"model": "local", "modelCache": hearthrackv1beta1.ParameterValue(key.Name)}
	if got, err := a.p.Reconcile(ctx, other); err != nil || got.Reason != "ModelCacheTaken" {
		t.Fatalf("got %+v, %v", got, err)
	}
	// A volume that was there is not ours to fill, or to delete.
	b := newPlacement(t, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
	b.reconcile("ForeignObject")
}

type noVolumes struct{ client.Client }

func (c noVolumes) Create(ctx context.Context, o client.Object, opts ...client.CreateOption) error {
	if _, ok := o.(*corev1.PersistentVolumeClaim); ok {
		return apierrors.NewForbidden(corev1.Resource("persistentvolumeclaims"), o.GetName(), nil)
	}
	return c.Client.Create(ctx, o, opts...)
}

func TestAVolumeTheManagerMayNotMakeIsNamed(t *testing.T) {
	a := newPlacement(t)
	a.p.client = noVolumes{a.c}
	a.reconcile("VolumeForbidden")
}

func TestClientsKnowANewModelByItsInstancesName(t *testing.T) {
	a := newPlacement(t)
	alias := func() string {
		args := a.deployment().Spec.Template.Spec.Containers[0].Args
		return args[slices.Index(args, "--alias")+1]
	}
	a.reconcile("RolloutInProgress")
	before := alias()
	a.svc.Spec.Parameters["model"] = "moe"
	a.reconcile("RolloutInProgress")
	if b, err := a.p.Bind(context.Background(), a.svc); err != nil || before != "helper" || alias() != before ||
		b.Endpoint != "http://helper.added.svc.cluster.local:8080" {
		t.Fatalf("%s then %s at %s, %v", before, alias(), b.Endpoint, err)
	}
}

func TestANewModelThatDoesNotStartIsStopped(t *testing.T) {
	a := newPlacement(t)
	a.reconcile("RolloutInProgress")
	a.age(2 * time.Hour)
	a.reconcile("RollingBack")
	a.reconcile("Stopped")
	if n := *a.deployment().Spec.Replicas; n != 0 {
		t.Fatalf("%d replicas", n)
	}
	a.reconcile("Stopped") // and stays so
	// Until someone asks again.
	a.svc.Spec.Parameters[acceptChangesParam] = hearthrackv1beta1.ParameterValue(a.svc.Status.Rollout.Pending.Code)
	a.reconcile("RolloutInProgress")
	if n := *a.deployment().Spec.Replicas; n != 1 {
		t.Fatalf("%d replicas", n)
	}
}

func TestANewModelThatServesIsNotStoppedForTheManagersSake(t *testing.T) {
	a := newPlacement(t)
	a.p.ask = func(context.Context, string, string) error { return errors.New("no route") }
	a.reconcile("RolloutInProgress")
	d := a.deployment()
	d.Status.ReadyReplicas, d.Status.UpdatedReplicas = 1, 1
	if err := a.c.Status().Update(context.Background(), d); err != nil {
		if err := a.c.Update(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	a.age(2 * time.Hour)
	a.reconcile("Provisioned")
}

func TestAModelNotInTheCatalogIsTriedWhereItWouldGo(t *testing.T) {
	a := newPlacement(t)
	m := entry("new", servicesv1beta1.InferenceModelSpec{
		WeightsMiB: 9000, Layers: 32, KVHeads: 8, HeadDim: 128, HFRepo: "example/new-GGUF:Q4_K_M",
	})
	try := func(at string) error {
		m.Annotations = map[string]string{TryAsAnnotation: at}
		_, err := a.p.SizeModel(context.Background(), m)
		return err
	}
	if err := try("added/LOW/cpu"); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, try("chat/LOW/cpu"), "not set aside")
	wantRefusal(t, try("added/LOW"), TryAsAnnotation)
	wantRefusal(t, try("added/LOW/gpu"), TryAsAnnotation)
}

func (a *placement) jobs() []batchv1.Job {
	a.t.Helper()
	var l batchv1.JobList
	if err := a.c.List(context.Background(), &l); err != nil {
		a.t.Fatal(err)
	}
	return l.Items
}

func (a *placement) endJob(how batchv1.JobConditionType) batchv1.Job {
	a.t.Helper()
	jobs := a.jobs()
	if len(jobs) != 1 {
		a.t.Fatalf("%d downloads", len(jobs))
	}
	j := jobs[0]
	j.UID = "job-1"
	if err := a.c.Update(context.Background(), &j); err != nil { // the UID
		a.t.Fatal(err)
	}
	j.Status.Conditions = []batchv1.JobCondition{{Type: how, Status: corev1.ConditionTrue}}
	if err := a.c.Status().Update(context.Background(), &j); err != nil {
		a.t.Fatal(err)
	}
	return j
}

func (a *placement) noDeployment() {
	a.t.Helper()
	err := a.c.Get(context.Background(), client.ObjectKeyFromObject(a.svc), &appsv1.Deployment{})
	if !apierrors.IsNotFound(err) {
		a.t.Fatalf("a server before its files: %v", err)
	}
}

func pinned(t *testing.T) *placement {
	t.Helper()
	a := newPlacement(t, entry("pinned", servicesv1beta1.InferenceModelSpec{
		WeightsMiB: 22000, Layers: 32, KVHeads: 8, HeadDim: 128, HFRepo: "example/pinned-GGUF:Q4_K_M",
		HFRevision: oldRevision, HFFile: "pinned.gguf",
	}))
	a.svc.Spec.Parameters["model"] = "pinned"
	return a
}

func TestAPinnedNewModelIsDownloadedBeforeItsServerIsMade(t *testing.T) {
	a := pinned(t)
	a.reconcile("Downloading")
	a.noDeployment()
	a.reconcile("Downloading")
	job := a.endJob(batchv1.JobComplete)
	spec := job.Spec.Template.Spec
	if spec.NodeSelector[serviceClassLabel] != "LOW" || *spec.SecurityContext.RunAsUser != runAsUser ||
		*spec.SecurityContext.FSGroup != runAsUser || spec.SecurityContext.SeccompProfile == nil {
		t.Errorf("not where and as the server: %+v %v", spec.SecurityContext, spec.NodeSelector)
	}
	c := spec.Containers[0]
	if c.Image != image || *job.Spec.BackoffLimit != 0 ||
		!slices.Contains(c.Env, corev1.EnvVar{Name: "RATE", Value: "15"}) {
		t.Errorf("%s %v", c.Image, c.Env)
	}

	a.reconcile("RolloutInProgress")
	args := parseArgs(a.deployment().Spec.Template.Spec.Containers[0].Args)
	want := "/models/models--example--pinned-GGUF/snapshots/" + oldRevision + "/pinned.gguf"
	if !slices.Equal(args["--alias"], []string{"helper"}) || !slices.Equal(args["--model"], []string{want}) {
		t.Fatalf("%v", args)
	}

	// The rate restarts nothing, and what the server loads is not fetched again.
	before := a.deployment().ResourceVersion
	if err := a.c.Delete(context.Background(), &job); err != nil {
		t.Fatal(err)
	}
	a.svc.Spec.Parameters[downloadParam] = "1"
	a.reconcile("RolloutInProgress")
	if a.deployment().ResourceVersion != before || len(a.jobs()) != 0 {
		t.Fatal("restarted, or downloaded again")
	}

	// Another commit: the server stays while it comes, and the deadline follows the rate.
	m := &servicesv1beta1.InferenceModel{}
	if err := a.c.Get(context.Background(), client.ObjectKey{Name: "pinned"}, m); err != nil {
		t.Fatal(err)
	}
	m.Spec.HFRevision = newRevision
	if err := a.c.Update(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	a.reconcile("Downloading")
	if a.deployment().ResourceVersion != before {
		t.Fatal("the server was changed")
	}
	if got := *a.jobs()[0].Spec.ActiveDeadlineSeconds; got <= 22000 || got <= int64(fetchDeadline/time.Second) {
		t.Fatalf("22000 MiB at 1 MiB/s in %ds", got)
	}
}

func TestAFailedDownloadOfANewModelWaitsForApproval(t *testing.T) {
	a := pinned(t)
	a.reconcile("Downloading")
	failed := a.endJob(batchv1.JobFailed)
	for range 2 {
		a.reconcile("DownloadFailed")
		if jobs := a.jobs(); len(jobs) != 1 || jobs[0].Name != failed.Name {
			t.Fatalf("made again without approval: %+v", jobs)
		}
	}
	a.noDeployment()
	a.svc.Spec.Parameters[acceptChangesParam] = hearthrackv1beta1.ParameterValue(a.svc.Status.Rollout.Pending.Code)
	a.reconcile("Downloading")
	if jobs := a.jobs(); len(jobs) != 1 || jobs[0].Name == failed.Name {
		t.Fatalf("%+v", jobs)
	}
	if a.svc.Status.Rollout.Pending != nil {
		t.Error("still to approve")
	}
}

func (a *placement) revise(revision string) {
	a.t.Helper()
	m := &servicesv1beta1.InferenceModel{}
	if err := a.c.Get(context.Background(), client.ObjectKey{Name: "pinned"}, m); err != nil {
		a.t.Fatal(err)
	}
	m.Spec.HFRevision = revision
	if err := a.c.Update(context.Background(), m); err != nil {
		a.t.Fatal(err)
	}
}

func TestTwoDownloadsNeverWriteOneVolume(t *testing.T) {
	a := pinned(t)
	a.reconcile("Downloading")
	// A finalizer stands for a pod that has not stopped yet.
	first := a.jobs()[0]
	first.Finalizers = []string{"test/pod"}
	if err := a.c.Update(context.Background(), &first); err != nil {
		t.Fatal(err)
	}
	a.revise(newRevision)
	for range 2 {
		a.reconcile("Downloading")
		if jobs := a.jobs(); len(jobs) != 1 || jobs[0].Name != first.Name || jobs[0].DeletionTimestamp == nil {
			t.Fatalf("the first is not on its way out alone: %+v", jobs)
		}
	}
	first = a.jobs()[0]
	first.Finalizers = nil
	if err := a.c.Update(context.Background(), &first); err != nil {
		t.Fatal(err)
	}
	a.reconcile("Downloading")
	if jobs := a.jobs(); len(jobs) != 1 || jobs[0].Name == first.Name {
		t.Fatalf("%+v", jobs)
	}
}

func TestAFailedDownloadOutlivesItsJob(t *testing.T) {
	a := pinned(t)
	a.reconcile("Downloading")
	failed := a.endJob(batchv1.JobFailed)
	a.reconcile("DownloadFailed")
	if err := a.c.Delete(context.Background(), &failed); err != nil {
		t.Fatal(err)
	}
	a.reconcile("DownloadFailed")
	if len(a.jobs()) != 0 {
		t.Fatal("tried again without approval")
	}
	a.svc.Spec.Parameters[acceptChangesParam] = hearthrackv1beta1.ParameterValue(a.svc.Status.Rollout.Pending.Code)
	a.reconcile("Downloading")
	if len(a.jobs()) != 1 || a.svc.Status.Rollout.FailedDownload != nil {
		t.Fatalf("%+v %+v", a.jobs(), a.svc.Status.Rollout.FailedDownload)
	}
}

// fetch.sh wants the second commit and its margin free beside the first, on a filesystem
// that does not give all of the volume.
func TestAPinnedModelsVolumeTakesTheNextCommit(t *testing.T) {
	a := pinned(t)
	a.reconcile("Downloading")
	var pvc corev1.PersistentVolumeClaim
	if err := a.c.Get(context.Background(), client.ObjectKey{Namespace: "added", Name: "helper-models"}, &pvc); err != nil {
		t.Fatal(err)
	}
	const model = 22000
	usable := pvc.Spec.Resources.Requests.Storage().Value() / bytesPerMiB * 93 / 100
	if free := usable - model; free < model+1+fetchMarginMiB {
		t.Fatalf("%d MiB free after the first commit", free)
	}
}

// lateJobs is a cache that has not seen any Job yet.
type lateJobs struct{ client.Client }

func (c lateJobs) List(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
	if _, ok := l.(*batchv1.JobList); ok {
		return nil
	}
	return c.Client.List(ctx, l, opts...)
}

func TestADownloadTheCacheDoesNotShowIsNotDeleted(t *testing.T) {
	a := pinned(t)
	a.p.client = lateJobs{a.c}
	a.reconcile("Downloading")
	first := a.jobs()
	a.reconcile("Downloading")
	if jobs := a.jobs(); len(first) != 1 || len(jobs) != 1 || jobs[0].ResourceVersion != first[0].ResourceVersion {
		t.Fatalf("%+v then %+v", first, jobs)
	}
}
