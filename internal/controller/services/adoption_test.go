package services

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
	"github.com/hearthrack/hearthrack/internal/services/provider/inference"
)

// Deleting a HearthService that adopted a server leaves the server, its Service and
// its weights, even under deletionPolicy Delete.
func TestDeletingAnAdoptionLeavesTheServerRunning(t *testing.T) {
	ctx := context.Background()
	sch := runtime.NewScheme()
	_ = corev1.AddToScheme(sch)
	_ = appsv1.AddToScheme(sch)
	_ = servicesv1beta1.AddToScheme(sch)

	const image = "ghcr.io/ggml-org/llama.cpp@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	at := metav1.ObjectMeta{Name: "chat", Namespace: "models"}
	app := map[string]string{"app": "chat"}
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "models", UID: "uid-1"},
		Spec: servicesv1beta1.HearthServiceSpec{
			Type: "inference", DeletionPolicy: "Delete",
			Parameters: map[string]hearthrackv1beta1.ParameterValue{
				"model": "m", "modelCache": "weights", "adopt": "true",
			},
		},
	}
	server := []client.Object{
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name: "chat", Namespace: "models",
				Annotations: map[string]string{"services.hearthrack.com/allow-adoption": "true"},
			},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: app},
				Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: app},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name: "server", Image: image,
							Args:         []string{"--host", "0.0.0.0", "--port", "8080", "-m", "/models/m.gguf", "-c", "4096"},
							VolumeMounts: []corev1.VolumeMount{{Name: "v", MountPath: "/models"}},
						}},
						Volumes: []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "weights"},
						}}},
					},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 1, UpdatedReplicas: 1},
		},
		&corev1.Service{ObjectMeta: at, Spec: corev1.ServiceSpec{Selector: app, Ports: []corev1.ServicePort{{Port: 8080}}}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "weights", Namespace: "models"}},
	}
	// What it made itself before it adopted.
	svc.Status.Provisioned = []servicesv1beta1.ProvisionedRef{
		{APIVersion: "apps/v1", Kind: "Deployment", Name: "chat", Namespace: "models"},
		{APIVersion: "v1", Kind: "Service", Name: "chat", Namespace: "models"},
	}
	early := svc.DeepCopy()
	early.Finalizers = []string{hearthServiceFinalizer}
	c := fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(svc).WithObjects(server...).WithObjects(svc,
		&servicesv1beta1.InferenceModel{
			ObjectMeta: metav1.ObjectMeta{Name: "m"},
			Spec:       servicesv1beta1.InferenceModelSpec{WeightsMiB: 1, Layers: 1, KVHeads: 1, HeadDim: 1, Image: image},
		}).Build()
	r := &HearthServiceReconciler{
		Client: c, Scheme: sch, Recorder: record.NewFakeRecorder(10),
		Registry: provider.NewRegistry(inference.New(7680, c, c)),
	}
	key := client.ObjectKeyFromObject(svc)
	pass := func() {
		t.Helper()
		if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}

	// Deleted before a pass could clear that list.
	if _, err := (&HearthServiceReconciler{Client: c, Scheme: sch}).reconcileDelete(ctx, early); err != nil {
		t.Logf("releasing a finalizer that is not stored: %v", err)
	}
	for _, o := range server {
		if err := c.Get(ctx, client.ObjectKeyFromObject(o), o.DeepCopyObject().(client.Object)); err != nil {
			t.Errorf("%T, deleted early: %v", o, err)
		}
	}

	pass()
	pass()
	var got servicesv1beta1.HearthService
	if err := c.Get(ctx, key, &got); err != nil {
		t.Fatal(err)
	}
	if ready := meta.FindStatusCondition(got.Status.Conditions, "Ready"); ready == nil || ready.Reason != "Adopted" {
		t.Fatalf("not adopted: %+v", ready)
	}
	if got.Status.Rollout == nil {
		t.Fatal("the rollout is not kept")
	}
	if len(got.Status.Provisioned) > 0 {
		t.Fatalf("still listed for deletion: %v", got.Status.Provisioned)
	}

	if err := c.Delete(ctx, &got); err != nil {
		t.Fatal(err)
	}
	pass()
	if err := c.Get(ctx, key, &got); !apierrors.IsNotFound(err) {
		t.Fatalf("the HearthService is still there: %v", err)
	}
	for _, o := range server {
		if err := c.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
			t.Errorf("%T: %v", o, err)
		} else if len(o.GetOwnerReferences()) > 0 {
			t.Errorf("%T would be collected: %v", o, o.GetOwnerReferences())
		}
	}
}

func TestAnEditMadeDuringAPassIsNotReportedAsSeen(t *testing.T) {
	ctx, sch := context.Background(), runtime.NewScheme()
	_ = servicesv1beta1.AddToScheme(sch)
	stored := &servicesv1beta1.HearthService{ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "models", Generation: 2}}
	c := fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(stored).WithObjects(stored).Build()
	read := stored.DeepCopy()
	read.Generation = 1
	r := &HearthServiceReconciler{Client: c, Scheme: sch}
	if err := r.setStatus(ctx, read, metav1.ConditionTrue, "Adopted", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	var got servicesv1beta1.HearthService
	if err := c.Get(ctx, client.ObjectKeyFromObject(stored), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.ObservedGeneration != 1 || got.Status.Conditions[0].ObservedGeneration != 1 {
		t.Fatalf("observed %d", got.Status.ObservedGeneration)
	}
}
