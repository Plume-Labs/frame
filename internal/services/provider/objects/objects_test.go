package objects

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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
	"github.com/hearthrack/hearthrack/internal/services/provider/bucketclaim"
)

const (
	ns  = "shop"
	uid = "11111111-2222-4333-8444-555555555555"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	s.AddKnownTypeWithName(bucketclaim.GVK, &unstructured.Unstructured{})
	list := bucketclaim.GVK
	list.Kind += "List"
	s.AddKnownTypeWithName(list, &unstructured.UnstructuredList{})
	return s
}

// liveClaim is a claim a chart rendered.
func liveClaim(phase string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"generateBucketName": "shop", "storageClassName": bucketclaim.Class},
		"status": map[string]any{"phase": phase},
	}}
	u.SetGroupVersionKind(bucketclaim.GVK)
	u.SetName("shop-files")
	u.SetNamespace(ns)
	u.SetUID(types.UID(uid))
	u.SetAnnotations(map[string]string{"meta.helm.sh/release-name": "shop"})
	return u
}

func service(params map[string]string, endpoint string) *servicesv1beta1.HearthService {
	spec := servicesv1beta1.HearthServiceSpec{Type: "objects", Parameters: map[string]hearthrackv1beta1.ParameterValue{}}
	for k, v := range params {
		spec.Parameters[k] = hearthrackv1beta1.ParameterValue(v)
	}
	// The binding Secret is named apart, as a default one would clash with the claim's.
	spec.Binding.SecretName = "shop-files-binding"
	svc := &servicesv1beta1.HearthService{ObjectMeta: metav1.ObjectMeta{Name: "shop-files", Namespace: ns}, Spec: spec}
	svc.Status.Binding.Endpoint = endpoint
	return svc
}

type writes struct{ creates, patches []string }

func newProvider(t *testing.T, objs ...client.Object) (*Provider, client.Client, *writes) {
	t.Helper()
	w := &writes{}
	c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build(), interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			w.creates = append(w.creates, o.GetName())
			return c.Create(ctx, o, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, o client.Object, p client.Patch, opts ...client.PatchOption) error {
			data, _ := p.Data(o)
			w.patches = append(w.patches, string(data))
			return c.Patch(ctx, o, p, opts...)
		},
	})
	return New(c), c, w
}

func reconcile(t *testing.T, p *Provider, svc *servicesv1beta1.HearthService) provider.Result {
	t.Helper()
	res, err := p.Reconcile(context.Background(), svc)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func get(t *testing.T, c client.Client) *unstructured.Unstructured {
	t.Helper()
	u := bucketclaim.New(service(nil, ""), "shop-files")
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(u), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSchemaIsOneTheWebhookEnforces(t *testing.T) {
	provider.NewRegistry(New(nil)) // panics otherwise
}

func TestSizeRefusesAdoptWithCreate(t *testing.T) {
	if _, err := New(nil).Size(map[string]string{"adoptUID": uid, "create": "true"}); err == nil {
		t.Fatal("accepted")
	}
}

func TestCreatesOnceAndClaimsWithoutOwning(t *testing.T) {
	p, c, w := newProvider(t)
	svc := service(map[string]string{"create": "true", "bucketName": "files"}, "")
	if res := reconcile(t, p, svc); res.Ready || res.Reason != ReasonProvisioning {
		t.Fatalf("%+v", res)
	}
	if len(w.creates) != 1 {
		t.Fatalf("creates: %v", w.creates)
	}
	got := get(t, c)
	if len(got.GetOwnerReferences()) != 0 {
		t.Error("the claim is data: no owner reference")
	}
	if got.GetAnnotations()[bucketclaim.KeepAnnotation] != bucketclaim.KeepValue || got.GetLabels()[bucketclaim.OwnerLabel] != "shop-files" {
		t.Errorf("metadata: %v %v", got.GetAnnotations(), got.GetLabels())
	}
	if class, _, _ := unstructured.NestedString(got.Object, "spec", "storageClassName"); class != bucketclaim.Class {
		t.Errorf("class %q", class)
	}
	if prefix, _, _ := unstructured.NestedString(got.Object, "spec", "generateBucketName"); prefix != "files" {
		t.Errorf("prefix %q", prefix)
	}
	// Again: it exists and is claimed, so nothing more is created.
	w.creates = nil
	if res := reconcile(t, p, svc); res.Reason != ReasonNotBound {
		t.Fatalf("%+v", res)
	}
	if len(w.creates) != 0 {
		t.Errorf("created twice: %v", w.creates)
	}
	if len(reconcile(t, p, svc).Provisioned) != 0 {
		t.Error("data object listed in provisioned")
	}
}

func TestDefaultPrefixIsTheServiceName(t *testing.T) {
	p, c, _ := newProvider(t)
	reconcile(t, p, service(map[string]string{"create": "true"}, ""))
	if prefix, _, _ := unstructured.NestedString(get(t, c).Object, "spec", "generateBucketName"); prefix != "shop-files" {
		t.Errorf("prefix %q", prefix)
	}
}

func TestNothingIsCreatedWithoutCreate(t *testing.T) {
	p, _, w := newProvider(t)
	if res := reconcile(t, p, service(nil, "")); res.Reason != ReasonClaimMissing {
		t.Fatalf("%+v", res)
	}
	if res := reconcile(t, p, service(map[string]string{"adoptUID": uid}, "")); res.Reason != ReasonAdoptionMissing {
		t.Fatalf("%+v", res)
	}
	if len(w.creates)+len(w.patches) != 0 {
		t.Errorf("wrote: %v %v", w.creates, w.patches)
	}
}

func TestAClaimThatServedAndVanishedIsNotRecreated(t *testing.T) {
	p, _, w := newProvider(t)
	res := reconcile(t, p, service(map[string]string{"create": "true"}, "rgw.svc:80"))
	if res.Reason != ReasonInstanceLost || len(w.creates) != 0 {
		t.Fatalf("%+v %v", res, w.creates)
	}
}

func TestAForeignClaimIsRefused(t *testing.T) {
	for name, params := range map[string]map[string]string{
		"nothing":   nil,
		"create":    {"create": "true"},
		"wrong uid": {"adoptUID": "99999999-2222-4333-8444-555555555555"},
	} {
		p, _, w := newProvider(t, liveClaim("Bound"))
		if res := reconcile(t, p, service(params, "")); res.Reason != ReasonNotOwned || res.Ready {
			t.Errorf("%s: %+v", name, res)
		}
		if len(w.patches)+len(w.creates) != 0 {
			t.Errorf("%s wrote: %v", name, w.patches)
		}
	}
}

func TestAdoptionWritesOnlyMetadata(t *testing.T) {
	p, c, w := newProvider(t, append(bindObjects(), liveClaim("Bound"))...)
	svc := service(map[string]string{"adoptUID": uid}, "")
	if res := reconcile(t, p, svc); !res.Ready {
		t.Fatalf("%+v", res)
	}
	if len(w.patches) != 1 || !strings.HasPrefix(w.patches[0], `{"metadata":`) || strings.Contains(w.patches[0], `"spec"`) {
		t.Fatalf("patches: %v", w.patches)
	}
	got := get(t, c)
	if got.GetAnnotations()["meta.helm.sh/release-name"] != "shop" || got.GetAnnotations()[ClaimedUIDAnnotation] != uid {
		t.Errorf("annotations: %v", got.GetAnnotations())
	}
	// Converged: no further write, and the UID is still compared.
	w.patches = nil
	if res := reconcile(t, p, svc); !res.Ready || len(w.patches) != 0 {
		t.Fatalf("%+v %v", res, w.patches)
	}
	got.SetUID("99999999-2222-4333-8444-555555555555")
	if err := c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	if res := reconcile(t, p, svc); res.Reason != ReasonNotOwned {
		t.Fatalf("a restored claim stays adopted: %+v", res)
	}
}

func TestDriftWritesNothing(t *testing.T) {
	obc := liveClaim("Bound")
	_ = unstructured.SetNestedField(obc.Object, "other-class", "spec", "storageClassName")
	p, _, w := newProvider(t, obc)
	if res := reconcile(t, p, service(map[string]string{"adoptUID": uid}, "")); res.Reason != ReasonSpecDrift || res.Ready {
		t.Fatalf("%+v", res)
	}
	if len(w.patches)+len(w.creates) != 0 {
		t.Errorf("wrote: %v", w.patches)
	}
}

func TestAPendingClaimIsNotReady(t *testing.T) {
	p, _, _ := newProvider(t, liveClaim("Pending"))
	res := reconcile(t, p, service(map[string]string{"adoptUID": uid}, ""))
	if res.Ready || res.Reason != ReasonNotBound || !strings.Contains(res.Message, "Pending") {
		t.Fatalf("%+v", res)
	}
}

func bindObjects() []client.Object {
	return []client.Object{
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shop-files"},
			Data: map[string]string{"BUCKET_HOST": "rgw.svc", "BUCKET_PORT": "80", "BUCKET_NAME": "shop-abc", "BUCKET_REGION": "r1"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shop-files"},
			Data: map[string][]byte{"AWS_ACCESS_KEY_ID": []byte("ak"), "AWS_SECRET_ACCESS_KEY": []byte("sk")}},
	}
}

func TestBindPublishesTheClaimsKeys(t *testing.T) {
	p, _, _ := newProvider(t, bindObjects()...)
	b, err := p.Bind(context.Background(), service(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"BUCKET_HOST": "rgw.svc", "BUCKET_PORT": "80", "BUCKET_NAME": "shop-abc", "BUCKET_REGION": "r1",
		"AWS_ACCESS_KEY_ID": "ak", "AWS_SECRET_ACCESS_KEY": "sk", "endpoint": "http://rgw.svc:80",
	}
	for k, v := range want {
		if string(b.Data[k]) != v {
			t.Errorf("%s = %q, want %q", k, b.Data[k], v)
		}
	}
	if b.Endpoint != "rgw.svc:80" || strings.Contains(b.Endpoint, "sk") {
		t.Errorf("endpoint %q", b.Endpoint)
	}
}

func TestBindNoneReadsNoSecret(t *testing.T) {
	c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(bindObjects()...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if _, ok := o.(*corev1.Secret); ok {
				t.Error("read a Secret")
			}
			return c.Get(ctx, k, o, opts...)
		},
	})
	b, err := New(c).Bind(context.Background(), service(map[string]string{"binding": "none"}, ""))
	if err != nil || !b.None || b.Endpoint != "rgw.svc:80" {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestBindSaysWhichGrantIsMissing(t *testing.T) {
	c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(bindObjects()...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if _, ok := o.(*corev1.Secret); ok {
				return apierrors.NewForbidden(corev1.Resource("secrets"), k.Name, errors.New("no"))
			}
			return c.Get(ctx, k, o, opts...)
		},
	})
	_, err := New(c).Bind(context.Background(), service(nil, ""))
	var forbidden *provider.SecretAccessForbidden
	if !errors.As(err, &forbidden) {
		t.Fatalf("%v", err)
	}
}

func TestBindingNameClashWritesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		secret string
		params map[string]string
		clash  bool
	}{
		"default secret name, default claim": {"", map[string]string{"create": "true"}, true},
		"secretName equal to the claim":      {"shop-files", map[string]string{"create": "true"}, true},
		"another secretName":                 {"other", map[string]string{"create": "true"}, false},
		"another claimName":                  {"", map[string]string{"create": "true", "claimName": "legacy"}, false},
		"binding none writes no Secret":      {"", map[string]string{"create": "true", "binding": "none"}, false},
	} {
		p, _, w := newProvider(t)
		svc := service(tc.params, "")
		svc.Spec.Binding.SecretName = tc.secret
		res := reconcile(t, p, svc)
		if got := res.Reason == ReasonNameClash; got != tc.clash {
			t.Errorf("%s: %+v", name, res)
		}
		if tc.clash && (len(w.creates)+len(w.patches) != 0 || !strings.Contains(res.Message, "claimName")) {
			t.Errorf("%s: wrote %v or unclear: %q", name, w.creates, res.Message)
		}
	}
}

func TestClaimNameIsWhatIsCreatedAndBound(t *testing.T) {
	p, c, _ := newProvider(t)
	svc := service(map[string]string{"create": "true", "claimName": "legacy"}, "")
	reconcile(t, p, svc)
	u := bucketclaim.New(svc, "legacy")
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(u), u); err != nil {
		t.Fatal(err)
	}
}

func TestBindRefusesIncompleteClaims(t *testing.T) {
	for name, mutate := range map[string]func(cm *corev1.ConfigMap, sec *corev1.Secret){
		"no host":       func(cm *corev1.ConfigMap, _ *corev1.Secret) { delete(cm.Data, "BUCKET_HOST") },
		"no bucket":     func(cm *corev1.ConfigMap, _ *corev1.Secret) { cm.Data["BUCKET_NAME"] = "" },
		"no access key": func(_ *corev1.ConfigMap, sec *corev1.Secret) { delete(sec.Data, "AWS_ACCESS_KEY_ID") },
		"empty secret":  func(_ *corev1.ConfigMap, sec *corev1.Secret) { sec.Data["AWS_SECRET_ACCESS_KEY"] = nil },
	} {
		objs := bindObjects()
		mutate(objs[0].(*corev1.ConfigMap), objs[1].(*corev1.Secret))
		p, _, _ := newProvider(t, objs...)
		b, err := p.Bind(context.Background(), service(nil, ""))
		if err == nil || b.Data != nil || b.Endpoint != "" {
			t.Errorf("%s: %+v %v", name, b, err)
		}
	}
}

func TestBindOmitsAnEmptyPort(t *testing.T) {
	objs := bindObjects()
	objs[0].(*corev1.ConfigMap).Data["BUCKET_PORT"] = ""
	p, _, _ := newProvider(t, objs...)
	b, err := p.Bind(context.Background(), service(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Data["BUCKET_PORT"]; ok || b.Endpoint != "rgw.svc" || string(b.Data["endpoint"]) != "http://rgw.svc" {
		t.Errorf("%q %q", b.Endpoint, b.Data)
	}
}

func TestAClaimOfAnotherServiceIsNotAdopted(t *testing.T) {
	obc := liveClaim("Bound")
	obc.SetLabels(map[string]string{bucketclaim.OwnerLabel: "shop-db"})
	p, _, w := newProvider(t, obc)
	res := reconcile(t, p, service(map[string]string{"adoptUID": uid}, ""))
	if res.Reason != ReasonNotOwned || res.Ready || len(w.patches) != 0 {
		t.Fatalf("%+v %v", res, w.patches)
	}
}

func TestAClaimThatAppearedMeanwhileIsNotClaimed(t *testing.T) {
	obc := liveClaim("Bound")
	first := true
	base := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(obc).Build()
	var patched, created int
	c := interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if first {
				first = false
				return apierrors.NewNotFound(schema.GroupResource{Resource: "objectbucketclaims"}, k.Name)
			}
			return c.Get(ctx, k, o, opts...)
		},
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			created++
			return nil
		},
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			patched++
			return nil
		},
	})
	svc := service(map[string]string{"create": "true", "claimName": "shop-files"}, "")
	res, err := New(c).Reconcile(context.Background(), svc)
	if err != nil || res.Reason != ReasonNotOwned || patched != 0 || created != 0 {
		t.Fatalf("%+v %v patched=%d created=%d", res, err, patched, created)
	}
}

func claimedClaim() *unstructured.Unstructured {
	obc := liveClaim("Bound")
	obc.SetLabels(map[string]string{bucketclaim.OwnerLabel: "shop-files"})
	obc.SetAnnotations(map[string]string{ClaimedUIDAnnotation: uid, bucketclaim.KeepAnnotation: bucketclaim.KeepValue})
	return obc
}

// A claim seen Bound has served, even when its binding never completes: the
// Secret is unreadable here, so status.binding.endpoint would never be written.
func TestABoundClaimWithADegradedBindingStillArmsTheGuard(t *testing.T) {
	obc := claimedClaim()
	cm := bindObjects()[0]
	var creates int
	base := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(obc, cm).Build()
	c := interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if _, ok := o.(*corev1.Secret); ok {
				return apierrors.NewForbidden(corev1.Resource("secrets"), k.Name, errors.New("no"))
			}
			return c.Get(ctx, k, o, opts...)
		},
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			creates++
			return nil
		},
	})
	p := New(c)
	svc := service(map[string]string{"create": "true"}, "")
	if res := reconcile(t, p, svc); !res.Ready {
		t.Fatalf("%+v", res)
	}
	if svc.Status.Binding.Endpoint == "" {
		t.Fatal("the guard is not armed")
	}
	if err := c.Delete(context.Background(), obc); err != nil {
		t.Fatal(err)
	}
	if res := reconcile(t, p, svc); res.Reason != ReasonInstanceLost || creates != 0 {
		t.Fatalf("%+v creates=%d", res, creates)
	}
}

func TestANameHeldByAConfigMapOrSecretIsNotClaimed(t *testing.T) {
	for name, obj := range map[string]client.Object{
		"secret":    &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shop-files"}},
		"configmap": &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shop-files"}},
	} {
		p, _, w := newProvider(t, obj)
		res := reconcile(t, p, service(map[string]string{"create": "true"}, ""))
		if res.Reason != ReasonNameTaken || len(w.creates) != 0 {
			t.Errorf("%s: %+v %v", name, res, w.creates)
		}
	}
}

func TestIncompleteClaimDataDegradesWithoutValues(t *testing.T) {
	objs := bindObjects()
	delete(objs[1].(*corev1.Secret).Data, "AWS_SECRET_ACCESS_KEY")
	p, _, _ := newProvider(t, append(objs, claimedClaim())...)
	res := reconcile(t, p, service(map[string]string{"create": "true"}, ""))
	if res.Ready || res.Reason != ReasonDataIncomplete || strings.Contains(res.Message, "sk") {
		t.Fatalf("%+v", res)
	}
}

func TestBindingNoneCreatesWithoutReadingSecrets(t *testing.T) {
	base := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	var creates int
	c := interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if _, ok := o.(*corev1.Secret); ok {
				return apierrors.NewForbidden(corev1.Resource("secrets"), k.Name, errors.New("no"))
			}
			return c.Get(ctx, k, o, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			creates++
			return c.Create(ctx, o, opts...)
		},
	})
	res := reconcile(t, New(c), service(map[string]string{"create": "true", "binding": "none"}, ""))
	if res.Reason != ReasonProvisioning || creates != 1 {
		t.Fatalf("%+v creates=%d", res, creates)
	}
}

func TestABoundClaimWithNoConfigMapStillArmsTheGuard(t *testing.T) {
	obc := claimedClaim()
	p, c, w := newProvider(t, obc)
	svc := service(map[string]string{"create": "true"}, "")
	if res := reconcile(t, p, svc); res.Reason != ReasonDataIncomplete {
		t.Fatalf("%+v", res)
	}
	if err := c.Delete(context.Background(), obc); err != nil {
		t.Fatal(err)
	}
	if res := reconcile(t, p, svc); res.Reason != ReasonInstanceLost || len(w.creates) != 0 {
		t.Fatalf("%+v %v", res, w.creates)
	}
}
