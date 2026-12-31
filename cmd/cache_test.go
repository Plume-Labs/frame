package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestManagerCache builds the manager's cache from managerCache against a real
// apiserver and checks what it holds against a live read of the same objects.
func TestManagerCache(t *testing.T) {
	env := &envtest.Environment{BinaryAssetsDirectory: envtestAssets()}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" && env.BinaryAssetsDirectory == "" {
		t.Skip("no envtest binaries: run through make test")
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sch := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(sch)
	live, err := client.New(cfg, client.Options{Scheme: sch})
	if err != nil {
		t.Fatal(err)
	}

	cacheOpts, clientOpts := managerCache()
	cacheOpts.Scheme = sch
	// A read of a type with no informer fails instead of starting one: a pod
	// read that reached the cache would show here as an error.
	cacheOpts.ReaderFailOnMissingInformer = true
	c, err := crcache.New(cfg, cacheOpts)
	if err != nil {
		t.Fatal(err)
	}
	clientOpts.Scheme = sch
	clientOpts.Cache.Reader = c
	cached, err := client.New(cfg, clientOpts)
	if err != nil {
		t.Fatal(err)
	}

	// Objects the manager must see though it never labelled them: an adopted
	// Deployment and its Service, a StatefulSet another tool made, a Job of
	// either producer. A label selector on any of these types fails here.
	ns := "default"
	labels := map[string]string{"app": "x"}
	tmpl := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: labels},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
	}
	jobTmpl := *tmpl.DeepCopy()
	jobTmpl.Spec.RestartPolicy = corev1.RestartPolicyNever
	unmarked := []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "adopted", Namespace: ns,
			Annotations: map[string]string{"services.hearthrack.com/allow-adoption": "true"}},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: tmpl}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "adopted", Namespace: ns},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}},
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "foreign", Namespace: ns},
			Spec: appsv1.StatefulSetSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: tmpl}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "job", Namespace: ns},
			Spec: batchv1.JobSpec{Template: jobTmpl}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", Labels: map[string]string{"class": "gpu"}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: ns, Labels: labels}, Spec: tmpl.Spec},
	}
	for _, o := range unmarked {
		if err := live.Create(ctx, o); err != nil {
			t.Fatalf("creating %T: %v", o, err)
		}
	}
	node := &corev1.Node{}
	if err := live.Get(ctx, client.ObjectKey{Name: "n"}, node); err != nil {
		t.Fatal(err)
	}
	node.Status.Images = []corev1.ContainerImage{{Names: []string{"busybox"}, SizeBytes: 1}}
	node.Status.Allocatable = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	if err := live.Status().Update(ctx, node); err != nil {
		t.Fatal(err)
	}

	for _, o := range unmarked[:5] {
		if _, err := c.GetInformer(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	go func() { _ = c.Start(ctx) }()
	if !c.WaitForCacheSync(ctx) {
		t.Fatal("cache did not sync")
	}

	for _, o := range unmarked {
		got := o.DeepCopyObject().(client.Object)
		if err := cached.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
			t.Errorf("%T %s not visible through the manager's client: %v", o, o.GetName(), err)
		}
	}
	var pods corev1.PodList
	err = cached.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels(labels))
	if err != nil || len(pods.Items) != 1 {
		t.Errorf("pods are not read live: %d pods, %v", len(pods.Items), err)
	}

	// Control: the live object carries what the cache drops, so the checks
	// below cannot pass on an object that never had it.
	if err := live.Get(ctx, client.ObjectKey{Name: "n"}, node); err != nil {
		t.Fatal(err)
	}
	if len(node.ManagedFields) == 0 || len(node.Status.Images) == 0 {
		t.Fatalf("control: the live Node has no managedFields or images to strip")
	}
	var fromCache corev1.Node
	_ = cached.Get(ctx, client.ObjectKey{Name: "n"}, &fromCache)
	if len(fromCache.ManagedFields) != 0 || len(fromCache.Status.Images) != 0 {
		t.Errorf("cached Node kept managedFields (%d) or images (%d)",
			len(fromCache.ManagedFields), len(fromCache.Status.Images))
	}
	// What the controllers read of a Node is still there.
	gpus := fromCache.Status.Allocatable.Name("nvidia.com/gpu", resource.DecimalSI)
	if fromCache.Labels["class"] != "gpu" || gpus.IsZero() {
		t.Errorf("cached Node lost its labels or allocatable: %+v", fromCache)
	}
	// A write made from a stripped object must not erase what was stripped.
	patch := client.MergeFrom(fromCache.DeepCopy())
	fromCache.Labels["patched"] = "yes"
	if err := cached.Patch(ctx, &fromCache, patch); err != nil {
		t.Fatal(err)
	}
	if err := live.Get(ctx, client.ObjectKey{Name: "n"}, node); err != nil {
		t.Fatal(err)
	}
	if node.Labels["patched"] != "yes" || len(node.Status.Images) == 0 {
		t.Errorf("patch through the cached client: labels %v, %d images left", node.Labels, len(node.Status.Images))
	}
	var d appsv1.Deployment
	_ = cached.Get(ctx, client.ObjectKey{Namespace: ns, Name: "adopted"}, &d)
	if len(d.ManagedFields) != 0 {
		t.Errorf("cached Deployment kept managedFields")
	}
}

func envtestAssets() string {
	entries, _ := os.ReadDir(filepath.Join("..", "bin", "k8s"))
	for _, e := range entries {
		if e.IsDir() {
			return filepath.Join("..", "bin", "k8s", e.Name())
		}
	}
	return ""
}
