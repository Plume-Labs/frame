/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package updater

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

func TestClusterActivityCountsWhatTheConsoleCounts(t *testing.T) {
	s := runtime.NewScheme()
	_ = hearthrackv1beta1.AddToScheme(s)
	job := func(name, reason string) *hearthrackv1beta1.HearthJob {
		return &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name},
			Status:     hearthrackv1beta1.HearthJobStatus{Conditions: []metav1.Condition{{Type: "Ready", Reason: reason, Status: "Unknown"}}},
		}
	}
	inst := func(name, phase string) *hearthrackv1beta1.HearthInstall {
		return &hearthrackv1beta1.HearthInstall{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name}, Status: hearthrackv1beta1.HearthInstallStatus{Phase: phase}}
	}
	repl := func(name, phase string) *hearthrackv1beta1.HearthOSDReplacement {
		return &hearthrackv1beta1.HearthOSDReplacement{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name}, Status: hearthrackv1beta1.HearthOSDReplacementStatus{Phase: phase}}
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		job("j1", "Running"), job("j2", "Completed"), job("j3", "Submitted"),
		inst("i1", "Installing"), inst("i2", "Ready"), inst("i3", "Failed"),
		repl("r1", "Draining"), repl("r2", "Succeeded"), repl("r3", "Cancelled"),
	).Build()
	a, err := ClusterActivity(c)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// No rook CRD in this scheme: an install without Ceph is not blocked by it.
	if a.RunningJobs != 1 || a.InstallsInProgress != 1 || a.OSDReplacementsActive != 1 || a.CephNotHealthy != "" {
		t.Fatalf("%+v", a)
	}
}

func cephCluster(ns, name, health string) *unstructured.Unstructured {
	cc := &unstructured.Unstructured{}
	cc.SetGroupVersionKind(schema.GroupVersionKind{Group: "ceph.rook.io", Version: "v1", Kind: "CephCluster"})
	cc.SetNamespace(ns)
	cc.SetName(name)
	if health != "" {
		_ = unstructured.SetNestedField(cc.Object, health, "status", "ceph", "health")
	}
	return cc
}

func cephClient(t *testing.T, funcs *interceptor.Funcs, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	gv := schema.GroupVersion{Group: "ceph.rook.io", Version: "v1"}
	s.AddKnownTypeWithName(gv.WithKind("CephCluster"), &unstructured.Unstructured{})
	s.AddKnownTypeWithName(gv.WithKind("CephClusterList"), &unstructured.UnstructuredList{})
	b := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...)
	if funcs != nil {
		b = b.WithInterceptorFuncs(*funcs)
	}
	return b.Build()
}

func TestCephNotHealthy(t *testing.T) {
	ctx := context.Background()
	failList := func(err error) *interceptor.Funcs {
		return &interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error { return err }}
	}
	gr := schema.GroupResource{Group: "ceph.rook.io", Resource: "cephclusters"}

	t.Run("no Ceph installed is no block", func(t *testing.T) {
		for _, err := range []error{
			&meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "ceph.rook.io", Kind: "CephCluster"}},
			apierrors.NewNotFound(gr, ""),
		} {
			if got, e := cephNotHealthy(ctx, cephClient(t, failList(err))); got != "" || e != nil {
				t.Errorf("%v: got %q, %v", err, got, e)
			}
		}
		if got, e := cephNotHealthy(ctx, cephClient(t, nil)); got != "" || e != nil {
			t.Errorf("no CephCluster: got %q, %v", got, e)
		}
	})
	t.Run("HEALTH_OK everywhere is no block", func(t *testing.T) {
		c := cephClient(t, nil, cephCluster("a", "x", "HEALTH_OK"), cephCluster("b", "y", "HEALTH_OK"))
		if got, e := cephNotHealthy(ctx, c); got != "" || e != nil {
			t.Fatalf("got %q, %v", got, e)
		}
	})
	t.Run("one cluster not OK blocks and is named", func(t *testing.T) {
		c := cephClient(t, nil, cephCluster("a", "x", "HEALTH_OK"), cephCluster("b", "y", "HEALTH_WARN"))
		if got, _ := cephNotHealthy(ctx, c); !strings.Contains(got, "HEALTH_WARN") || !strings.Contains(got, "b/y") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("a missing health is not health", func(t *testing.T) {
		if got, _ := cephNotHealthy(ctx, cephClient(t, nil, cephCluster("a", "x", ""))); got == "" {
			t.Fatal("a cluster with no reported health passed")
		}
	})
	t.Run("a read not granted blocks instead of failing", func(t *testing.T) {
		got, err := cephNotHealthy(ctx, cephClient(t, failList(apierrors.NewForbidden(gr, "", errors.New("no grant")))))
		if got == "" || err != nil {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("a transient read error is retried, not a refusal", func(t *testing.T) {
		for _, err := range []error{
			apierrors.NewTimeoutError("slow", 1),
			apierrors.NewInternalError(errors.New("boom")),
			apierrors.NewServiceUnavailable("down"),
			errors.New("dial tcp: connection refused"),
			context.Canceled,
		} {
			if got, e := cephNotHealthy(ctx, cephClient(t, failList(err))); got != "" || e == nil {
				t.Errorf("%v: got %q, %v", err, got, e)
			}
		}
	})
}

func TestClusterActivityDoesNotTurnAStopIntoARefusal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stop := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, o ...client.ListOption) error {
		if _, ok := l.(*unstructured.UnstructuredList); ok {
			cancel()
			return context.Canceled
		}
		return c.List(ctx, l, o...)
	}}
	s := runtime.NewScheme()
	_ = hearthrackv1beta1.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(*stop).Build()
	if _, err := ClusterActivity(c)(ctx); err == nil {
		t.Fatal("a stop during the Ceph read became a reason instead of an error")
	}
}
