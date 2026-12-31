package services

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// refusingProvisioner refuses its volume, with a message the test can change.
type refusingProvisioner struct {
	stubProvisioner
	message *string
}

func (p refusingProvisioner) Reconcile(context.Context, *servicesv1beta1.HearthService) (provider.Result, error) {
	return provider.Result{Reason: provider.ReasonVolumeNotDedicated, Message: *p.message}, nil
}

// A refused volume changes nothing on the Deployment: a Warning Event says why, once per
// refusal and not on every requeue.
func TestVolumeRefusalIsAWarningEventOnce(t *testing.T) {
	sch := runtime.NewScheme()
	_ = corev1.AddToScheme(sch)
	_ = servicesv1beta1.AddToScheme(sch)
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "llm", Namespace: "apps", Finalizers: []string{hearthServiceFinalizer}},
		Spec:       servicesv1beta1.HearthServiceSpec{Type: "stub"},
	}
	c := fake.NewClientBuilder().WithScheme(sch).WithObjects(svc).WithStatusSubresource(&servicesv1beta1.HearthService{}).Build()
	rec := record.NewFakeRecorder(16)
	message := "volume v is not given"
	r := &HearthServiceReconciler{Client: c, Scheme: sch, Recorder: rec,
		Registry: provider.NewRegistry(refusingProvisioner{message: &message})}
	pass := func() {
		t.Helper()
		if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(svc)}); err != nil {
			t.Fatal(err)
		}
	}
	warnings := func() int {
		n := 0
		for {
			select {
			case e := <-rec.Events:
				if !strings.HasPrefix(e, corev1.EventTypeWarning+" "+provider.ReasonVolumeNotDedicated) {
					t.Fatalf("event %q, want a %s Warning", e, provider.ReasonVolumeNotDedicated)
				}
				n++
			default:
				return n
			}
		}
	}

	pass()
	if n := warnings(); n != 1 {
		t.Fatalf("%d events on the first refusal, want 1", n)
	}
	if cond, _ := fetchReady(t, c, client.ObjectKeyFromObject(svc)); cond == nil || cond.Message != message {
		t.Fatalf("Ready condition %+v, want the refusal's message", cond)
	}
	pass()
	if n := warnings(); n != 0 {
		t.Fatalf("%d events on a requeue of the same refusal, want none", n)
	}
	message = "volume w is not given"
	pass()
	if n := warnings(); n != 1 {
		t.Fatalf("%d events on another refusal, want 1", n)
	}
}
