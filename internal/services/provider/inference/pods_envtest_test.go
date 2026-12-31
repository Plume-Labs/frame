package inference

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// TestPodListsAreFilteredByTheAPIServer runs both cluster-wide pod lists against a real
// apiserver, which alone says whether it takes their field selectors.
func TestPodListsAreFilteredByTheAPIServer(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join(root, "config", "crd", "bases")}}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		dirs, _ := filepath.Glob(filepath.Join(root, "bin", "k8s", "*"))
		if len(dirs) == 0 {
			t.Skip("no envtest binaries: run through make test")
		}
		env.BinaryAssetsDirectory = dirs[0]
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	ctx := context.Background()
	sch := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, servicesv1beta1.AddToScheme} {
		if err := add(sch); err != nil {
			t.Fatal(err)
		}
	}
	live, err := client.NewWithWatch(cfg, client.Options{Scheme: sch})
	if err != nil {
		t.Fatal(err)
	}
	pod := func(name, node string, phase corev1.PodPhase) {
		o := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Image: "busybox"}}}}
		if err := live.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
		o.Status.Phase = phase
		if err := live.Status().Update(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	pod("running", "n", corev1.PodRunning)
	pod("unscheduled", "", corev1.PodPending)
	pod("succeeded", "n", corev1.PodSucceeded)
	pod("failed", "n", corev1.PodFailed)

	var listed [][]string
	c := interceptor.NewClient(live, interceptor.Funcs{
		List: func(ctx context.Context, inner client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			err := inner.List(ctx, list, opts...)
			if pods, ok := list.(*corev1.PodList); ok {
				o := (&client.ListOptions{}).ApplyOptions(opts)
				if o.Raw == nil || o.Raw.ResourceVersion != "0" {
					t.Errorf("pods listed past the watch cache: %+v", o.Raw)
				}
				names := make([]string, 0, len(pods.Items))
				for i := range pods.Items {
					names = append(names, pods.Items[i].Name)
				}
				slices.Sort(names)
				listed = append(listed, names)
			}
			return err
		},
	})
	p := New(7680, c, c)
	if err := live.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "added", Labels: map[string]string{modelsNamespaceLabel: yes}}}); err != nil {
		t.Fatal(err)
	}
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "added"},
		Spec:       servicesv1beta1.HearthServiceSpec{ServiceClass: "LOW"},
	}
	// No node of the class: both refuse, once the pods are listed.
	wantRefusal(t, p.room(ctx, client.ObjectKeyFromObject(svc), "LOW", provider.Sizing{CPU: "1", Memory: "1Gi"}, false),
		"no node of service class")
	wantRefusal(t, p.cardFree(ctx, svc), "no node of service class")
	want := [][]string{{"running"}, {"running", "unscheduled"}}
	if !slices.EqualFunc(listed, want, slices.Equal) {
		t.Fatalf("listed %v, want %v", listed, want)
	}
}
