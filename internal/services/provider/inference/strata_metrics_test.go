package inference

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// A made-up key: the tests look for it in every message.
const fakeKey = "not-a-real-key-0000"

const strataSample = `{"live":{"state":"generating","queued":0,"parallel":2,"running":1,"waiting":0,"tok_s":29.4,"tok_s_mean":31.3},
"hardware":{"gpu_util":99,"gpu_mem_used":8154578944,"gpu_mem_total":8589934592,"gpu_temp":48,"cpu":45.2,"ram_used":45118103552,"ram_total":67278082048},
"hardware_static":{"gpu_name":"Tesla P4"},"engine":{"vram_free_mib":681,"batch_slots":2},"history":[1,2,3],"requests":{"a":"b"}}`

// strataServer answers like Strata: /health open, /metrics behind the key.
func strataServer(t *testing.T, metrics string, health string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("/health was sent a credential")
		}
		_, _ = fmt.Fprint(w, health)
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fakeKey {
			http.Error(w, "bad key, expected "+fakeKey, http.StatusUnauthorized) // an engine that echoes
			return
		}
		_, _ = fmt.Fprint(w, metrics)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func TestReadStrataSummarizesWhatItReads(t *testing.T) {
	s := strataServer(t, strataSample, `{"loaded":true}`)
	m, err := readStrataAt(context.Background(), s.URL, fakeKey)
	if err != nil {
		t.Fatal(err)
	}
	if m.ObservedAt.IsZero() || m.GPUName != "Tesla P4" {
		t.Fatalf("got %+v", m)
	}
	// 8154578944 B = 7777 MiB, 8589934592 B = 8192 MiB: used never exceeds total.
	if *m.GPUMemoryUsedMiB != 7777 || *m.GPUMemoryTotalMiB != 8192 || *m.GPUMemoryUsedMiB > *m.GPUMemoryTotalMiB {
		t.Errorf("memory %d/%d MiB", *m.GPUMemoryUsedMiB, *m.GPUMemoryTotalMiB)
	}
	if *m.GPUUtilPercent != 99 || *m.Queued != 0 || *m.Running != 1 || *m.Parallel != 2 || *m.TokensPerSecond != 29 {
		t.Errorf("got %+v", m)
	}
}

func TestReadStrataToleratesAbsentFields(t *testing.T) {
	for _, body := range []string{`{}`, `{"live":{},"hardware":null}`} {
		s := strataServer(t, body, `ok`)
		m, err := readStrataAt(context.Background(), s.URL, fakeKey)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if m.GPUUtilPercent != nil || m.Queued != nil || m.GPUMemoryUsedMiB != nil || m.TokensPerSecond != nil || m.GPUName != "" {
			t.Errorf("%s: absent figures must stay absent, got %+v", body, m)
		}
	}
	// A negative figure is dropped rather than published; one of the wrong type is a failure.
	s := strataServer(t, `{"live":{"queued":-3}}`, `{}`)
	if m, err := readStrataAt(context.Background(), s.URL, fakeKey); err != nil || m.Queued != nil {
		t.Errorf("negative queue: %+v, %v", m, err)
	}
	s = strataServer(t, `{"hardware":{"gpu_util":"x"}}`, `{}`)
	if m, err := readStrataAt(context.Background(), s.URL, fakeKey); err == nil {
		t.Errorf("a figure of the wrong type was read: %+v", m)
	}
}

func TestReadStrataBoundsWhatItPublishes(t *testing.T) {
	long := strings.Repeat("é", 200) + `\u0000\u001b`
	s := strataServer(t, `{"hardware":{"gpu_util":900,"gpu_mem_total":1e30},"live":{"queued":1e12},"hardware_static":{"gpu_name":"`+long+`"}}`, `{}`)
	m, err := readStrataAt(context.Background(), s.URL, fakeKey)
	if err != nil {
		t.Fatal(err)
	}
	if *m.GPUUtilPercent > 100 || *m.GPUMemoryTotalMiB > gpuMiBMax || *m.Queued > metricMax || len(m.GPUName) > strataGPUNameMax {
		t.Errorf("out of the CRD's bounds: %+v", m)
	}
	if strings.ContainsAny(m.GPUName, "\x00\x1b") {
		t.Errorf("control characters in the name %q", m.GPUName)
	}
}

func TestReadStrataFailuresCarryNoKeyNorEngineText(t *testing.T) {
	huge := `{"history":[` + strings.Repeat("1,", strataMetricsBytes) + `1]}`
	cases := map[string]struct {
		key, metrics, health string
	}{
		"no key":     {"", strataSample, `{}`},
		"wrong key":  {"another-fake-key", strataSample, `{}`},
		"truncated":  {fakeKey, strataSample[:80], `{}`},
		"huge":       {fakeKey, huge, `{}`},
		"not loaded": {fakeKey, strataSample, `{"loaded":false}`},
	}
	for name, c := range cases {
		s := strataServer(t, c.metrics, c.health)
		m, err := readStrataAt(context.Background(), s.URL, c.key)
		if err == nil || m != nil {
			t.Errorf("%s: got %+v, %v, want a failure", name, m, err)
			continue
		}
		for _, secret := range []string{fakeKey, c.key, "bad key", s.URL, "127.0.0.1"} {
			if secret != "" && strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error %q carries %q", name, err, secret)
			}
		}
	}
}

func TestReadStrataDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = fmt.Fprint(w, strataSample)
	}))
	defer other.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer s.Close()
	if _, err := readStrataAt(context.Background(), s.URL, fakeKey); err == nil || hits.Load() != 0 {
		t.Fatalf("err %v, %d hits on the other host: a redirect must be a failure, and not followed", err, hits.Load())
	}
}

func TestReadStrataWithoutAnEngine(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	url := s.URL
	s.Close()
	if _, err := readStrataAt(context.Background(), url, fakeKey); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("err %v, want a failure that names no address", err)
	}
}

// observeFixture is a Strata instance with its key Secret and a ready pod, with every
// Secret call the provider makes recorded.
func observeFixture(t *testing.T) (*Provider, *servicesv1beta1.HearthService, *[]string) {
	t.Helper()
	sch := runtime.NewScheme()
	_ = corev1.AddToScheme(sch)
	_ = appsv1.AddToScheme(sch)
	_ = servicesv1beta1.AddToScheme(sch)
	svc := &servicesv1beta1.HearthService{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "apps"},
		Spec:       servicesv1beta1.HearthServiceSpec{Type: "inference", Parameters: map[string]hearthrackv1beta1.ParameterValue{"model": "big"}},
	}
	secretCalls := &[]string{}
	inner := fake.NewClientBuilder().WithScheme(sch).WithObjects(strataModel(),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "chat-inference-key", Namespace: "apps"}, Data: map[string][]byte{apiKeyDataKey: []byte(fakeKey)}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "apps"}, Data: map[string][]byte{apiKeyDataKey: []byte("x")}},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: "apps", Labels: map[string]string{"app": "chat"}},
			Status:     corev1.PodStatus{PodIP: "192.0.2.7", Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		}).Build()
	c := interceptor.NewClient(inner, interceptor.Funcs{
		Get: func(ctx context.Context, w client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				*secretCalls = append(*secretCalls, "get "+key.Namespace+"/"+key.Name)
			}
			return w.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, w client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*corev1.SecretList); ok {
				*secretCalls = append(*secretCalls, "list")
			}
			return w.List(ctx, list, opts...)
		},
	})
	return New(7680, c, c), svc, secretCalls
}

func TestObserveReadsOneSecretByNameInTheServicesNamespace(t *testing.T) {
	p, svc, calls := observeFixture(t)
	var gotIP, gotKey string
	p.readStrata = func(_ context.Context, ip, key string) (*servicesv1beta1.ServiceMetrics, error) {
		gotIP, gotKey = ip, key
		return &servicesv1beta1.ServiceMetrics{}, nil
	}
	m, err := p.Observe(context.Background(), svc)
	if err != nil || m == nil {
		t.Fatalf("%v, %v", m, err)
	}
	if gotIP != "192.0.2.7" || gotKey != fakeKey {
		t.Errorf("read %q with a key of %d bytes", gotIP, len(gotKey))
	}
	if len(*calls) != 1 || (*calls)[0] != "get apps/chat-inference-key" {
		t.Fatalf("Secret calls %v, want one get of the instance's key, by name, in its namespace", *calls)
	}
}

func TestObserveHasNothingToReadForLlamaCpp(t *testing.T) {
	p, svc, calls := observeFixture(t)
	svc.Spec.Parameters["model"] = "llama-3.1-8b-instruct"
	p.readStrata = func(context.Context, string, string) (*servicesv1beta1.ServiceMetrics, error) {
		t.Error("read a llama.cpp server as if it were Strata")
		return nil, nil
	}
	if m, err := p.Observe(context.Background(), svc); m != nil || err != nil || len(*calls) != 0 {
		t.Fatalf("%v, %v, secrets %v", m, err, *calls)
	}
}

func TestObserveErrorsCarryNoKey(t *testing.T) {
	p, svc, _ := observeFixture(t)
	p.readStrata = func(context.Context, string, string) (*servicesv1beta1.ServiceMetrics, error) {
		return nil, errors.New("a reader that quoted " + fakeKey)
	}
	_, err := p.Observe(context.Background(), svc)
	if err == nil || strings.Contains(err.Error(), fakeKey) {
		t.Fatalf("%v: want a failure without the key", err)
	}
}

func TestObserveOfAnInstanceWithoutItsKeyFails(t *testing.T) {
	p, svc, _ := observeFixture(t)
	svc.Name = "gone" // neither its key nor its pod are there
	_, err := p.Observe(context.Background(), svc)
	var forbidden *provider.SecretAccessForbidden
	if err == nil || errors.As(err, &forbidden) {
		t.Fatalf("%v, want a plain failure", err)
	}
}

// A pod that answers /health late and then holds /metrics must not keep the reader for
// more than one delay in all.
func TestReadStrataHasOneBudgetForBothRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			time.Sleep(3 * time.Second)
		} else {
			select {
			case <-r.Context().Done():
			case <-time.After(strataMetricsTimeout + 3*time.Second):
			}
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	start := time.Now()
	_, err := readStrataAt(context.Background(), srv.URL, "k")
	if err == nil {
		t.Fatal("a reader that timed out reported success")
	}
	if d := time.Since(start); d > strataMetricsTimeout+time.Second {
		t.Fatalf("the read took %s", d)
	}
}
