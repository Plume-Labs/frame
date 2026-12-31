package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
	"github.com/hearthrack/hearthrack/internal/services/provider/bucketclaim"
	"github.com/hearthrack/hearthrack/internal/services/provider/objects"
)

// An objects service adopting a claim under another name than its own becomes
// Ready with the default binding, and the claim's own Secret is only read.
func TestObjectsServiceWithAnotherClaimNameBindsWithoutTouchingTheClaimSecret(t *testing.T) {
	const uid = "11111111-2222-4333-8444-555555555555"
	sch := runtime.NewScheme()
	_ = corev1.AddToScheme(sch)
	_ = servicesv1beta1.AddToScheme(sch)
	sch.AddKnownTypeWithName(bucketclaim.GVK, &unstructured.Unstructured{})
	list := bucketclaim.GVK
	list.Kind += "List"
	sch.AddKnownTypeWithName(list, &unstructured.UnstructuredList{})

	obc := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"storageClassName": bucketclaim.Class},
		"status": map[string]any{"phase": "Bound"},
	}}
	obc.SetGroupVersionKind(bucketclaim.GVK)
	obc.SetName("shop-claim")
	obc.SetNamespace("apps")
	obc.SetUID(types.UID(uid))
	claimSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "shop-claim"},
		Data: map[string][]byte{"AWS_ACCESS_KEY_ID": []byte("ak"), "AWS_SECRET_ACCESS_KEY": []byte("sk")}}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "shop-claim"},
		Data: map[string]string{"BUCKET_HOST": "rgw.svc", "BUCKET_PORT": "80", "BUCKET_NAME": "shop-abc"}}
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "files", Namespace: "apps", Finalizers: []string{hearthServiceFinalizer}},
		Spec: servicesv1beta1.HearthServiceSpec{Type: "objects", Parameters: map[string]hearthrackv1beta1.ParameterValue{
			"adoptUID": uid, "claimName": "shop-claim",
		}},
	}
	inner := fake.NewClientBuilder().WithScheme(sch).WithObjects(svc, obc, claimSecret, cm).
		WithStatusSubresource(&servicesv1beta1.HearthService{}).Build()
	c := interceptor.NewClient(inner, interceptor.Funcs{
		Update: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
			if s, ok := o.(*corev1.Secret); ok && s.Name == "shop-claim" {
				t.Error("wrote the claim's Secret")
			}
			return w.Update(ctx, o, opts...)
		},
	})
	r := &HearthServiceReconciler{Client: c, Scheme: sch, Recorder: record.NewFakeRecorder(16),
		Registry: provider.NewRegistry(objects.New(c))}
	key := client.ObjectKeyFromObject(svc)
	for range 2 {
		if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	cond, got := fetchReady(t, c, key)
	if cond == nil || cond.Status != metav1.ConditionTrue || got.Status.Binding.SecretRef == nil || got.Status.Binding.SecretRef.Name != "files" {
		t.Fatalf("%+v %+v", cond, got.Status.Binding)
	}
	var bound corev1.Secret
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "apps", Name: "files"}, &bound); err != nil {
		t.Fatal(err)
	}
	if string(bound.Data["BUCKET_NAME"]) != "shop-abc" || string(bound.Data["AWS_SECRET_ACCESS_KEY"]) != "sk" {
		t.Errorf("%v", bound.Data)
	}
	var untouched corev1.Secret
	_ = c.Get(context.Background(), client.ObjectKeyFromObject(claimSecret), &untouched)
	if len(untouched.Data) != 2 || len(untouched.OwnerReferences) != 0 {
		t.Errorf("the claim's Secret changed: %+v", untouched)
	}
}

// The default binding on a default claim name is the clash itself: refused, nothing written.
func TestObjectsServiceDefaultNamesDegradeInTheController(t *testing.T) {
	sch := runtime.NewScheme()
	_ = corev1.AddToScheme(sch)
	_ = servicesv1beta1.AddToScheme(sch)
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "files", Namespace: "apps", Finalizers: []string{hearthServiceFinalizer}},
		Spec:       servicesv1beta1.HearthServiceSpec{Type: "objects", Parameters: map[string]hearthrackv1beta1.ParameterValue{"create": "true"}},
	}
	inner := fake.NewClientBuilder().WithScheme(sch).WithObjects(svc).WithStatusSubresource(&servicesv1beta1.HearthService{}).Build()
	r := &HearthServiceReconciler{Client: inner, Scheme: sch, Recorder: record.NewFakeRecorder(16),
		Registry: provider.NewRegistry(objects.New(inner))}
	key := client.ObjectKeyFromObject(svc)
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if cond, _ := fetchReady(t, inner, key); cond == nil || cond.Reason != objects.ReasonNameClash {
		t.Fatalf("%+v", cond)
	}
}

// objectsFixture is a Bound, claimed objects service on the real provider.
func objectsFixture(t *testing.T, fns interceptor.Funcs, objs ...client.Object) (*HearthServiceReconciler, client.Client, client.ObjectKey, *unstructured.Unstructured) {
	t.Helper()
	const uid = "11111111-2222-4333-8444-555555555555"
	sch := runtime.NewScheme()
	_ = corev1.AddToScheme(sch)
	_ = servicesv1beta1.AddToScheme(sch)
	sch.AddKnownTypeWithName(bucketclaim.GVK, &unstructured.Unstructured{})
	list := bucketclaim.GVK
	list.Kind += "List"
	sch.AddKnownTypeWithName(list, &unstructured.UnstructuredList{})
	obc := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"storageClassName": bucketclaim.Class},
		"status": map[string]any{"phase": "Bound"},
	}}
	obc.SetGroupVersionKind(bucketclaim.GVK)
	obc.SetName("shop-claim")
	obc.SetNamespace("apps")
	obc.SetUID(types.UID(uid))
	obc.SetLabels(map[string]string{bucketclaim.OwnerLabel: "files"})
	obc.SetAnnotations(map[string]string{"services.hearthrack.com/claimed-uid": uid})
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "files", Namespace: "apps", Finalizers: []string{hearthServiceFinalizer}},
		Spec: servicesv1beta1.HearthServiceSpec{Type: "objects", Parameters: map[string]hearthrackv1beta1.ParameterValue{
			"create": "true", "claimName": "shop-claim",
		}},
	}
	all := append([]client.Object{svc, obc}, objs...)
	inner := fake.NewClientBuilder().WithScheme(sch).WithObjects(all...).WithStatusSubresource(&servicesv1beta1.HearthService{}).Build()
	c := interceptor.NewClient(inner, fns)
	r := &HearthServiceReconciler{Client: c, Scheme: sch, Recorder: record.NewFakeRecorder(16), Registry: provider.NewRegistry(objects.New(c))}
	return r, c, client.ObjectKeyFromObject(svc), obc
}

func claimConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "shop-claim"},
		Data: map[string]string{"BUCKET_HOST": "rgw.svc", "BUCKET_PORT": "80", "BUCKET_NAME": "shop-abc"}}
}

// A Bound claim whose Secret cannot be read leaves the binding degraded; the
// claim's deletion must still be seen, in the status the controller persisted.
func TestObjectsClaimDeletedWhileTheBindingWasDegradedIsNotRecreated(t *testing.T) {
	var creates int
	r, c, key, obc := objectsFixture(t, interceptor.Funcs{
		Get: func(ctx context.Context, w client.WithWatch, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if _, ok := o.(*corev1.Secret); ok && k.Name == "shop-claim" {
				return apierrors.NewForbidden(corev1.Resource("secrets"), k.Name, errors.New("no"))
			}
			return w.Get(ctx, k, o, opts...)
		},
		Create: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			if o.GetObjectKind().GroupVersionKind().Kind == "ObjectBucketClaim" {
				creates++
			}
			return w.Create(ctx, o, opts...)
		},
	}, claimConfigMap())
	ctx := context.Background()
	req := reconcile.Request{NamespacedName: key}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	cond, got := fetchReady(t, c, key)
	if cond == nil || cond.Reason != provider.ReasonSecretAccessForbidden || got.Status.Binding.Endpoint == "" {
		t.Fatalf("%+v %+v", cond, got.Status.Binding)
	}
	if err := c.Delete(ctx, obc); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if cond, _ := fetchReady(t, c, key); cond == nil || cond.Reason != objects.ReasonInstanceLost || creates != 0 {
		t.Fatalf("%+v creates=%d", cond, creates)
	}
}

// A key that disappears from a Bound claim's Secret takes the service out of Ready.
func TestObjectsServiceLeavesReadyWhenTheClaimDataIsIncomplete(t *testing.T) {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "shop-claim"},
		Data: map[string][]byte{"AWS_ACCESS_KEY_ID": []byte("ak"), "AWS_SECRET_ACCESS_KEY": []byte("sk")}}
	r, c, key, _ := objectsFixture(t, interceptor.Funcs{}, claimConfigMap(), secret)
	ctx := context.Background()
	req := reconcile.Request{NamespacedName: key}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if cond, _ := fetchReady(t, c, key); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("%+v", cond)
	}
	var live corev1.Secret
	_ = c.Get(ctx, client.ObjectKeyFromObject(secret), &live)
	delete(live.Data, "AWS_SECRET_ACCESS_KEY")
	if err := c.Update(ctx, &live); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	cond, _ := fetchReady(t, c, key)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != objects.ReasonDataIncomplete || strings.Contains(cond.Message, "sk") {
		t.Fatalf("%+v", cond)
	}
}
