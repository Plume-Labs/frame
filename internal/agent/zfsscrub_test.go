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

package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// scrubExec records every argv and answers from a table keyed by pool.
type scrubExec struct {
	calls  [][]string
	stderr map[string]string
	fail   map[string]error
}

func (s *scrubExec) Exec(argv []string) (string, string, error) {
	s.calls = append(s.calls, slices.Clone(argv))
	pool := argv[len(argv)-1]
	return "", s.stderr[pool], s.fail[pool]
}

func present(pools ...hearthrackv1beta1.ZPool) *hearthrackv1beta1.ZFSStatus {
	return &hearthrackv1beta1.ZFSStatus{State: hearthrackv1beta1.StackPresent, Pools: pools}
}

func TestScrubPoolsStartsEachHealthyPoolUnderTimeout(t *testing.T) {
	x := &scrubExec{}
	got, err := ScrubPools(x, present(
		hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"},
		hearthrackv1beta1.ZPool{Name: "tank", Health: "DEGRADED"},
		hearthrackv1beta1.ZPool{Name: "dead", Health: "SUSPENDED"},
		hearthrackv1beta1.ZPool{Name: "gone", Health: "FAULTED"},
	))
	if err != nil {
		t.Fatalf("ScrubPools: %v", err)
	}
	if !slices.Equal(got, []string{"rpool", "tank"}) {
		t.Fatalf("started %v, want [rpool tank]", got)
	}
	want := append(slices.Clone(timeoutPrefix), "zpool", "scrub", "rpool")
	if len(x.calls) != 2 || !slices.Equal(x.calls[0], want) {
		t.Fatalf("calls = %q, want first %q", x.calls, want)
	}
}

// A name that could read as an option, or carry anything but a pool name,
// never reaches the executor — whatever a hostile host printed in zpool list.
func TestScrubPoolsRefusesANameThatIsNotAPool(t *testing.T) {
	for _, name := range []string{"-s", "--help", "tank;reboot", "", "1tank", "tank/ds", strings.Repeat("a", 256)} {
		x := &scrubExec{}
		_, err := ScrubPools(x, present(hearthrackv1beta1.ZPool{Name: name, Health: "ONLINE"}))
		if err == nil {
			t.Errorf("pool %q: no error", name)
		}
		if len(x.calls) != 0 {
			t.Errorf("pool %q reached the executor: %q", name, x.calls)
		}
	}
}

func TestExecScrubRefusesAnythingButTheStart(t *testing.T) {
	for _, argv := range [][]string{
		{"zpool", "scrub", "-s", "tank"},
		{"zpool", "scrub", "-p", "tank"},
		{"zpool", "destroy", "tank"},
		{"zpool", "scrub"},
		{"zpool", "scrub", "-s"},
	} {
		x := &scrubExec{}
		if _, err := execScrub(x, argv); err == nil || len(x.calls) != 0 {
			t.Errorf("%q: err=%v calls=%q, want a refusal before the executor", argv, err, x.calls)
		}
	}
}

func TestScrubPoolsTakesAScrubAlreadyRunningAsStarted(t *testing.T) {
	x := &scrubExec{
		stderr: map[string]string{"tank": "cannot scrub tank: currently scrubbing; use 'zpool scrub -s' to cancel the current scrub"},
		fail:   map[string]error{"tank": errors.New("exit status 1")},
	}
	got, err := ScrubPools(x, present(hearthrackv1beta1.ZPool{Name: "tank", Health: "ONLINE"}))
	if err != nil || !slices.Equal(got, []string{"tank"}) {
		t.Fatalf("got %v, %v; want [tank], nil", got, err)
	}
}

func TestScrubPoolsFailsWhenNothingCanScrub(t *testing.T) {
	cases := map[string]*hearthrackv1beta1.ZFSStatus{
		"unread":      nil,
		"absent":      {State: hearthrackv1beta1.StackAbsent},
		"busy":        {State: hearthrackv1beta1.StackBusy},
		"no pool":     present(),
		"all faulted": present(hearthrackv1beta1.ZPool{Name: "tank", Health: "FAULTED"}),
		// Pools past the read's cap would go unscrubbed while the node is
		// recorded as scrubbed: nothing starts at all.
		"capped read": {State: hearthrackv1beta1.StackPresent, PoolsOmitted: 1,
			Pools: []hearthrackv1beta1.ZPool{{Name: "tank", Health: "ONLINE"}}},
	}
	for name, zfs := range cases {
		x := &scrubExec{}
		if _, err := ScrubPools(x, zfs); err == nil {
			t.Errorf("%s: no error", name)
		}
		if len(x.calls) != 0 {
			t.Errorf("%s: executor called %q", name, x.calls)
		}
	}
}

// One pool failing fails the whole request, but the others still start: a
// partial scrub is reported, not hidden.
func TestScrubPoolsReportsAFailedStart(t *testing.T) {
	x := &scrubExec{
		stderr: map[string]string{"tank": "cannot scrub tank: pool I/O is currently suspended"},
		fail:   map[string]error{"tank": errors.New("exit status 1")},
	}
	got, err := ScrubPools(x, present(
		hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"},
		hearthrackv1beta1.ZPool{Name: "tank", Health: "ONLINE"},
	))
	if err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("err = %v, want the suspended pool's reason", err)
	}
	if !slices.Equal(got, []string{"rpool"}) {
		t.Fatalf("started %v, want [rpool]", got)
	}
}

func scrubNode(t *testing.T, ann map[string]string) client.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(newDiskStatusScheme(t)).
		WithObjects(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Annotations: ann}}).Build()
}

func nodeAnnotations(t *testing.T, c client.Client) map[string]string {
	t.Helper()
	var n corev1.Node
	if err := c.Get(context.Background(), client.ObjectKey{Name: "n1"}, &n); err != nil {
		t.Fatal(err)
	}
	return n.Annotations
}

var scrubClock = func() time.Time { return time.Date(2026, 11, 8, 2, 0, 0, 0, time.UTC) }

func TestServiceScrubRequestStartsAndAcknowledgesOnce(t *testing.T) {
	const req = "2026-11-08T01:59:00Z"
	c := scrubNode(t, map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: req})
	x := &scrubExec{}
	zfs := present(hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"})
	if err := ServiceScrubRequest(context.Background(), c, "n1", zfs, x, scrubClock); err != nil {
		t.Fatal(err)
	}
	ann := nodeAnnotations(t, c)
	if ann[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation] != req {
		t.Fatalf("acknowledged = %q, want %q", ann[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation], req)
	}
	if ann[hearthrackv1beta1.ZFSScrubStartedAtAnnotation] != "2026-11-08T02:00:00Z" {
		t.Fatalf("started-at = %q", ann[hearthrackv1beta1.ZFSScrubStartedAtAnnotation])
	}
	// The same request again: nothing runs.
	if err := ServiceScrubRequest(context.Background(), c, "n1", zfs, x, scrubClock); err != nil {
		t.Fatal(err)
	}
	if len(x.calls) != 1 {
		t.Fatalf("zpool ran %d times, want once", len(x.calls))
	}
}

func TestServiceScrubRequestDoesNothingWithoutARequestOrARead(t *testing.T) {
	zfs := present(hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"})
	for name, tc := range map[string]struct {
		ann map[string]string
		zfs *hearthrackv1beta1.ZFSStatus
	}{
		"no request":  {nil, zfs},
		"no read yet": {map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: "2026-11-08T01:59:00Z"}, nil},
	} {
		c := scrubNode(t, tc.ann)
		x := &scrubExec{}
		if err := ServiceScrubRequest(context.Background(), c, "n1", tc.zfs, x, scrubClock); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(x.calls) != 0 {
			t.Errorf("%s: zpool ran", name)
		}
		if _, ok := nodeAnnotations(t, c)[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation]; ok {
			t.Errorf("%s: acknowledged", name)
		}
	}
}

// A failed start is not acknowledged: the controller must not record a scrub
// that never ran.
func TestServiceScrubRequestLeavesAFailedStartUnacknowledged(t *testing.T) {
	c := scrubNode(t, map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: "2026-11-08T01:59:00Z"})
	x := &scrubExec{fail: map[string]error{"rpool": errors.New("exit status 1")}}
	err := ServiceScrubRequest(context.Background(), c, "n1",
		present(hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"}), x, scrubClock)
	if err == nil {
		t.Fatal("no error")
	}
	if _, ok := nodeAnnotations(t, c)[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation]; ok {
		t.Fatal("a failed start was acknowledged")
	}
}

// A request older than the agent takes, or not a timestamp, never runs: a
// leftover must not scrub outside the window, beside another node.
func TestServiceScrubRequestIgnoresAStaleRequest(t *testing.T) {
	for _, req := range []string{"2026-11-08T01:00:00Z", "now"} {
		c := scrubNode(t, map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: req})
		x := &scrubExec{}
		if err := ServiceScrubRequest(context.Background(), c, "n1",
			present(hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"}), x, scrubClock); err == nil {
			t.Errorf("%s: no error", req)
		}
		if len(x.calls) != 0 {
			t.Errorf("%s: zpool ran", req)
		}
	}
}

// A pool name with a space is one argument, never split.
func TestScrubPoolsPassesASpacedNameAsOneArgument(t *testing.T) {
	x := &scrubExec{}
	if _, err := ScrubPools(x, present(hearthrackv1beta1.ZPool{Name: "data pool", Health: "ONLINE"})); err != nil {
		t.Fatal(err)
	}
	if got := x.calls[0][len(x.calls[0])-1]; got != "data pool" {
		t.Fatalf("last argument %q", got)
	}
}

// The acknowledgement is written under the node's resourceVersion: a request
// re-issued between the read and the write is not acknowledged under the
// old value.
func TestServiceScrubRequestDoesNotAcknowledgeAMovedRequest(t *testing.T) {
	const req = "2026-11-08T01:59:00Z"
	base := fake.NewClientBuilder().WithScheme(newDiskStatusScheme(t)).
		WithObjects(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Annotations: map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: req}}})
	var c client.Client
	moved := false
	c = base.WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			if !moved {
				moved = true
				var n corev1.Node
				if err := cl.Get(ctx, client.ObjectKey{Name: "n1"}, &n); err != nil {
					return err
				}
				n.Annotations[hearthrackv1beta1.ZFSScrubRequestedAnnotation] = "2026-11-08T02:00:00Z"
				if err := cl.Update(ctx, &n); err != nil {
					return err
				}
			}
			return cl.Patch(ctx, obj, p, opts...)
		},
	}).Build()
	x := &scrubExec{}
	err := ServiceScrubRequest(context.Background(), c, "n1",
		present(hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"}), x, scrubClock)
	if err == nil {
		t.Fatal("no error: the acknowledgement went through a moved request")
	}
	if len(x.calls) != 0 {
		t.Fatal("zpool ran for a request that was no longer the one read")
	}
	if _, ok := nodeAnnotations(t, c)[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation]; ok {
		t.Fatal("acknowledged under the old value")
	}
}

// onExec runs a hook before each zpool call.
type onExec struct {
	scrubExec
	hook func()
}

func (o *onExec) Exec(argv []string) (string, string, error) {
	o.hook()
	return o.scrubExec.Exec(argv)
}

// The acknowledgement lands before zpool runs: a request re-issued while the
// scrub starts is then seen as new, instead of being swallowed by an
// acknowledgement written afterwards.
func TestServiceScrubRequestAcknowledgesBeforeStarting(t *testing.T) {
	const req = "2026-11-08T01:59:00Z"
	c := scrubNode(t, map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: req})
	var seen string
	x := &onExec{hook: func() { seen = nodeAnnotations(t, c)[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation] }}
	if err := ServiceScrubRequest(context.Background(), c, "n1",
		present(hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"}), x, scrubClock); err != nil {
		t.Fatal(err)
	}
	if seen != req {
		t.Fatalf("acknowledged = %q when zpool ran, want %q", seen, req)
	}
}

// One pool started is a scrub that runs: the acknowledgement stays, so the
// controller does not ask for it again, and the error still surfaces.
func TestServiceScrubRequestKeepsTheAcknowledgementOnAPartialStart(t *testing.T) {
	const req = "2026-11-08T01:59:00Z"
	c := scrubNode(t, map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: req})
	x := &scrubExec{fail: map[string]error{"tank": errors.New("exit status 1")}}
	err := ServiceScrubRequest(context.Background(), c, "n1", present(
		hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"},
		hearthrackv1beta1.ZPool{Name: "tank", Health: "ONLINE"},
	), x, scrubClock)
	if err == nil {
		t.Fatal("no error for the pool that failed to start")
	}
	if got := nodeAnnotations(t, c)[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation]; got != req {
		t.Fatalf("acknowledged = %q, want %q", got, req)
	}
}

// When the retraction itself fails the acknowledgement stays, and the error
// says both things went wrong.
func TestServiceScrubRequestReportsAFailedRetraction(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newDiskStatusScheme(t)).
		WithObjects(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Annotations: map[string]string{
			hearthrackv1beta1.ZFSScrubRequestedAnnotation: "2026-11-08T01:59:00Z"}}}).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				if _, acked := obj.GetAnnotations()[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation]; !acked {
					return errors.New("apiserver unavailable")
				}
				return cl.Patch(ctx, obj, p, opts...)
			},
		}).Build()
	x := &scrubExec{fail: map[string]error{"rpool": errors.New("exit status 1")}}
	err := ServiceScrubRequest(context.Background(), c, "n1",
		present(hearthrackv1beta1.ZPool{Name: "rpool", Health: "ONLINE"}), x, scrubClock)
	if err == nil || !strings.Contains(err.Error(), "retracting") || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("error = %v, want both the failed start and the failed retraction", err)
	}
	if got := nodeAnnotations(t, c)[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation]; got != "2026-11-08T01:59:00Z" {
		t.Fatalf("acknowledged = %q, want it left in place", got)
	}
}

// A read no scrub can start from is refused before the acknowledgement: no
// write to the Node, so no write-and-retract on every tick.
func TestServiceScrubRequestWritesNothingWhenNoScrubCanStart(t *testing.T) {
	const req = "2026-11-08T01:59:00Z"
	for name, zfs := range map[string]*hearthrackv1beta1.ZFSStatus{
		"read failed": {State: hearthrackv1beta1.StackError},
		"busy":        {State: hearthrackv1beta1.StackBusy},
		"omitted":     {State: hearthrackv1beta1.StackPresent, PoolsOmitted: 1, Pools: []hearthrackv1beta1.ZPool{{Name: "a", Health: "ONLINE"}}},
		"no pool":     present(hearthrackv1beta1.ZPool{Name: "x", Health: "FAULTED"}),
	} {
		writes := 0
		c := fake.NewClientBuilder().WithScheme(newDiskStatusScheme(t)).
			WithObjects(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Annotations: map[string]string{
				hearthrackv1beta1.ZFSScrubRequestedAnnotation: req}}}).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
					writes++
					return cl.Patch(ctx, obj, p, opts...)
				},
			}).Build()
		x := &scrubExec{}
		if err := ServiceScrubRequest(context.Background(), c, "n1", zfs, x, scrubClock); err == nil {
			t.Errorf("%s: no error", name)
		}
		if writes != 0 || len(x.calls) != 0 {
			t.Errorf("%s: %d Node writes, %d zpool calls, want none", name, writes, len(x.calls))
		}
	}
}
