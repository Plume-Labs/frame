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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

const ns = "hearthrack-system"

func deployment(namespace, name string, ready int32, containers ...corev1.Container) *appsv1.Deployment {
	one := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: containers}}},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: ready},
	}
}

func release(version string, verified bool, over func(*hearthrackv1beta1.HearthRelease)) *hearthrackv1beta1.HearthRelease {
	r := &hearthrackv1beta1.HearthRelease{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "r-" + strings.ReplaceAll(version, ".", "-")},
		Spec:       hearthrackv1beta1.HearthReleaseSpec{Version: version, Channel: "stable", Images: map[string]string{"ui": "ui@" + version, "uiproxy": "proxy@" + version}},
		Status:     hearthrackv1beta1.HearthReleaseStatus{Verified: verified},
	}
	if over != nil {
		over(r)
	}
	return r
}

func updateReq(name string, ts time.Time, spec hearthrackv1beta1.HearthUpdateSpec, status hearthrackv1beta1.HearthUpdateStatus) *hearthrackv1beta1.HearthUpdate {
	return &hearthrackv1beta1.HearthUpdate{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(ts)},
		Spec:       spec, Status: status,
	}
}

type recFixture struct {
	r *Reconciler
	c client.Client
}

// newFixture runs 1.0.0 (ui, uiproxy in one Deployment), with the given extra objects.
func newRecFixture(t *testing.T, uiReady int32, extra ...client.Object) recFixture {
	t.Helper()
	s := runtime.NewScheme()
	_ = appsv1.AddToScheme(s)
	_ = hearthrackv1beta1.AddToScheme(s)
	ui := deployment("cluster-control", "cluster-control-ui", uiReady,
		corev1.Container{Name: "ui", Image: "ui@1.0.0"}, corev1.Container{Name: "uiproxy", Image: "proxy@1.0.0"})
	objs := append([]client.Object{ui}, extra...)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(ui, &hearthrackv1beta1.HearthUpdate{}, &hearthrackv1beta1.HearthRelease{}).Build()
	w := map[string]Workload{
		"uiproxy": DefaultWorkloads()["uiproxy"],
		"ui":      DefaultWorkloads()["ui"],
	}
	k := &KubeCluster{Client: c, Workloads: w, ReadyTimeout: 100 * time.Millisecond, PollEvery: 5 * time.Millisecond}
	return recFixture{c: c, r: &Reconciler{Client: c, Cluster: k, Namespace: ns, Now: func() time.Time { return time.Unix(1700000000, 0) }}}
}

func (f recFixture) status(t *testing.T) hearthrackv1beta1.HearthUpdateStatus {
	t.Helper()
	var u hearthrackv1beta1.HearthUpdate
	if err := f.c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "u1"}, &u); err != nil {
		t.Fatal(err)
	}
	return u.Status
}

func (f recFixture) uiImage(t *testing.T) string {
	t.Helper()
	var d appsv1.Deployment
	if err := f.c.Get(context.Background(), client.ObjectKey{Namespace: "cluster-control", Name: "cluster-control-ui"}, &d); err != nil {
		t.Fatal(err)
	}
	return d.Spec.Template.Spec.Containers[0].Image + "," + d.Spec.Template.Spec.Containers[1].Image
}

var t0 = time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

func TestReconcileAppliesAVerifiedUpdate(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	st := f.status(t)
	if st.Phase != hearthrackv1beta1.UpdatePhaseSucceeded || st.FromVersion != "1.0.0" {
		t.Fatalf("status = %+v", st)
	}
	if got := f.uiImage(t); got != "ui@1.1.0,proxy@1.1.0" {
		t.Fatalf("images = %s", got)
	}
	for _, c := range st.Components {
		if c.State != "Ready" {
			t.Fatalf("component %+v", c)
		}
	}
}

func TestReconcileRefusesAnUnverifiedReleaseAndTouchesNothing(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", false, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0", Force: true}, hearthrackv1beta1.HearthUpdateStatus{}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	st := f.status(t)
	if st.Phase != hearthrackv1beta1.UpdatePhaseRefused || !strings.Contains(st.Message, RefusedUnverified) {
		t.Fatalf("status = %+v", st)
	}
	if got := f.uiImage(t); got != "ui@1.0.0,proxy@1.0.0" {
		t.Fatalf("a refused update changed %s", got)
	}
}

func TestReconcileRevertsWhenTheHealthGateFails(t *testing.T) {
	// The Deployment never becomes ready (fake clusters do not roll out).
	f := newRecFixture(t, 0, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0", Force: true}, hearthrackv1beta1.HearthUpdateStatus{}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	st := f.status(t)
	// The revert cannot get healthy either, so the honest outcome is Failed with a message.
	if st.Phase != hearthrackv1beta1.UpdatePhaseFailed || !strings.Contains(st.Message, "manual intervention") {
		t.Fatalf("status = %+v", st)
	}
	if got := f.uiImage(t); got != "ui@1.0.0,proxy@1.0.0" {
		t.Fatalf("images were not put back: %s", got)
	}
}

func cephErr(context.Context) (Activity, error) { return Activity{CephNotHealthy: "HEALTH_ERR"}, nil }

func TestReconcileUnderHealthErrRefusesUnlessForced(t *testing.T) {
	for _, force := range []bool{false, true} {
		f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
			updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0", Force: force}, hearthrackv1beta1.HearthUpdateStatus{}))
		f.r.Activity = cephErr
		if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
			t.Fatal(err)
		}
		st, img := f.status(t), f.uiImage(t)
		if force && (st.Phase != hearthrackv1beta1.UpdatePhaseSucceeded || img != "ui@1.1.0,proxy@1.1.0") {
			t.Fatalf("forced: status = %+v, images = %s", st, img)
		}
		if !force && (st.Phase != hearthrackv1beta1.UpdatePhaseRefused || !strings.Contains(st.Message, RefusedCephNotHealthy) || img != "ui@1.0.0,proxy@1.0.0") {
			t.Fatalf("unforced: status = %+v, images = %s", st, img)
		}
	}
}

func TestReconcileRetriesWhenTheActivityCannotBeRead(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	f.r.Activity = func(context.Context) (Activity, error) { return Activity{}, errors.New("connection refused") }
	if _, err := f.r.Reconcile(context.Background(), "u1"); err == nil {
		t.Fatal("an unreadable activity did not ask for a retry")
	}
	if st := f.status(t); st.Phase == hearthrackv1beta1.UpdatePhaseRefused || st.Phase == hearthrackv1beta1.UpdatePhaseFailed || f.uiImage(t) != "ui@1.0.0,proxy@1.0.0" {
		t.Fatalf("status = %+v, images = %s", st, f.uiImage(t))
	}
}

func TestReconcileWaitsBehindAnUpdateInProgress(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u0", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{Phase: hearthrackv1beta1.UpdatePhaseApplying}),
		updateReq("u1", t0.Add(time.Minute), hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	after, err := f.r.Reconcile(context.Background(), "u1")
	if err != nil || after == 0 {
		t.Fatalf("after=%v err=%v", after, err)
	}
	if f.status(t).Phase != "" {
		t.Fatal("a queued request was started")
	}
}

func TestReconcileServesTheOldestRequestFirst(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u0", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}),
		updateReq("u1", t0.Add(time.Minute), hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	after, _ := f.r.Reconcile(context.Background(), "u1")
	if after == 0 || f.status(t).Phase != "" {
		t.Fatal("the newer request jumped the queue")
	}
}

func TestReconcileLeavesDecidedRequestsAlone(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{Phase: hearthrackv1beta1.UpdatePhaseRefused, Message: "x"}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	if f.uiImage(t) != "ui@1.0.0,proxy@1.0.0" || f.status(t).Message != "x" {
		t.Fatal("a decided request was acted on again")
	}
}

func TestReconcileRollsBackToThePreviousVersion(t *testing.T) {
	// 1.0.0 -> 1.1.0 succeeded earlier; the cluster now runs 1.1.0.
	f := newRecFixture(t, 1,
		release("1.0.0", true, nil), release("1.1.0", true, func(r *hearthrackv1beta1.HearthRelease) { r.Spec.RollbackSafeTo = "1.0.0" }),
		updateReq("u0", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{Phase: hearthrackv1beta1.UpdatePhaseSucceeded, FromVersion: "1.0.0"}),
		updateReq("u1", t0.Add(time.Hour), hearthrackv1beta1.HearthUpdateSpec{Rollback: true}, hearthrackv1beta1.HearthUpdateStatus{}))
	// Put the cluster on 1.1.0 first.
	var d appsv1.Deployment
	_ = f.c.Get(context.Background(), client.ObjectKey{Namespace: "cluster-control", Name: "cluster-control-ui"}, &d)
	d.Spec.Template.Spec.Containers[0].Image, d.Spec.Template.Spec.Containers[1].Image = "ui@1.1.0", "proxy@1.1.0"
	if err := f.c.Update(context.Background(), &d); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	if st := f.status(t); st.Phase != hearthrackv1beta1.UpdatePhaseSucceeded {
		t.Fatalf("status = %+v", st)
	}
	if got := f.uiImage(t); got != "ui@1.0.0,proxy@1.0.0" {
		t.Fatalf("images = %s", got)
	}
}

func TestDetectCurrentDoesNotGuessBetweenEqualMatches(t *testing.T) {
	rels := map[string]Release{
		"1.1.0": {Images: map[string]string{"ui": "ui@b"}},
		"1.2.0": {Images: map[string]string{"ui": "ui@b"}},
	}
	if v := DetectCurrent([]Running{{Component: "ui", Image: "ui@b"}}, rels); v != "" {
		t.Fatalf("guessed %q", v)
	}
	rels["1.2.0"] = Release{Images: map[string]string{"ui": "ui@b", "uiproxy": "p@c"}}
	if v := DetectCurrent([]Running{{Component: "ui", Image: "ui@b"}, {Component: "uiproxy", Image: "p@c"}}, rels); v != "1.2.0" {
		t.Fatalf("got %q", v)
	}
}

func TestReconcileResumesAnInterruptedUpdate(t *testing.T) {
	// ui was done, uiproxy not: the journal says so and the cluster agrees.
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{
			Phase: hearthrackv1beta1.UpdatePhaseApplying, FromVersion: "1.0.0",
			Components: []hearthrackv1beta1.UpdateComponentStatus{
				{Name: "uiproxy", From: "proxy@1.0.0", To: "proxy@1.1.0", State: "Applying"},
				{Name: "ui", From: "ui@1.0.0", To: "ui@1.1.0", State: "Ready"},
			},
		}))
	// Ceph went bad after the start: it is checked once, before, so the update goes on.
	f.r.Activity = cephErr
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	if st := f.status(t); st.Phase != hearthrackv1beta1.UpdatePhaseSucceeded {
		t.Fatalf("status = %+v", st)
	}
	if got := f.uiImage(t); got != "ui@1.0.0,proxy@1.1.0" {
		// ui was journalled Ready, so it is not touched again.
		t.Fatalf("images = %s", got)
	}
}

func TestReconcileDoesNotReportRefusedWhenAnInterruptedUpdateCannotResume(t *testing.T) {
	// The target lost its verification during the restart.
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", false, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{
			Phase: hearthrackv1beta1.UpdatePhaseApplying, FromVersion: "1.0.0",
		}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	st := f.status(t)
	if st.Phase != hearthrackv1beta1.UpdatePhaseFailed || !strings.Contains(st.Message, "by hand") {
		t.Fatalf("status = %+v", st)
	}
}

func TestReconcileFailsHonestlyAfterAnInterruptedRevert(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{Phase: hearthrackv1beta1.UpdatePhaseRollingBack}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	if st := f.status(t); st.Phase != hearthrackv1beta1.UpdatePhaseFailed {
		t.Fatalf("status = %+v", st)
	}
}

func TestReconcileLeavesAnInterruptedRunForTheNextStart(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	ctx, cancel := context.WithCancel(context.Background())
	f.r.Cluster = &stopsOnSetImage{WorkCluster: f.r.Cluster, stop: cancel} // the updater is being stopped
	if _, err := f.r.Reconcile(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if st := f.status(t); st.Phase != hearthrackv1beta1.UpdatePhaseApplying {
		t.Fatalf("an interrupted update was decided: %+v", st)
	}
}

// stopsOnSetImage cancels the context once the first image is patched, and
// waits like the real cluster does: by looking at the context.
type stopsOnSetImage struct {
	WorkCluster
	stop func()
}

func (s *stopsOnSetImage) SetImage(ctx context.Context, c, img string) error {
	err := s.WorkCluster.SetImage(ctx, c, img)
	s.stop()
	return err
}

func (s *stopsOnSetImage) WaitReady(ctx context.Context, c string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.WorkCluster.WaitReady(ctx, c)
}

const newUpdaterImage = "ghcr.io/hearthrack/hearthrack-updater@sha256:2222222222222222222222222222222222222222222222222222222222222222"

func TestReconcileAsksTheOperatorToApplyTheUpdaterImage(t *testing.T) {
	withUpdater := func(r *hearthrackv1beta1.HearthRelease) { r.Spec.Images[UpdaterComponent] = newUpdaterImage }
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, withUpdater),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	st := f.status(t)
	if st.Phase != hearthrackv1beta1.UpdatePhaseApplying || st.Step != "Applying updater" {
		t.Fatalf("the update is not over while the updater is still to be applied: %+v", st)
	}
	if st.Updater == nil || st.Updater.To != newUpdaterImage || st.Updater.State != hearthrackv1beta1.UpdaterPending {
		t.Fatalf("updater request = %+v", st.Updater)
	}
	// The updater is asked for, never patched by the updater itself.
	if got := f.uiImage(t); got != "ui@1.1.0,proxy@1.1.0" {
		t.Fatalf("images = %s", got)
	}
}

func TestReconcileAsksNothingWhenTheReleaseHasNoUpdaterImage(t *testing.T) {
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	if st := f.status(t); st.Updater != nil {
		t.Fatalf("updater request = %+v", st.Updater)
	}
}

func TestReconcileUpdaterOnlyReleaseIsNotNothingToChange(t *testing.T) {
	withUpdater := func(r *hearthrackv1beta1.HearthRelease) {
		// Fewer images than 1.0.0 names, so the running version stays 1.0.0.
		r.Spec.Images = map[string]string{"ui": "ui@1.0.0", UpdaterComponent: newUpdaterImage}
	}
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.0.1", true, withUpdater),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.0.1"}, hearthrackv1beta1.HearthUpdateStatus{}))
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	st := f.status(t)
	if st.Phase != hearthrackv1beta1.UpdatePhaseApplying || st.Updater == nil || st.Updater.To != newUpdaterImage {
		t.Fatalf("status = %+v", st)
	}
}

func TestReconcileWaitsWhileTheOperatorReplacesTheUpdater(t *testing.T) {
	busy := updateReq("u0", t0.Add(-time.Hour), hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"},
		hearthrackv1beta1.HearthUpdateStatus{Phase: hearthrackv1beta1.UpdatePhaseSucceeded,
			Updater: &hearthrackv1beta1.UpdaterStatus{To: newUpdaterImage, State: hearthrackv1beta1.UpdaterApplying}})
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil), busy,
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{}))
	after, err := f.r.Reconcile(context.Background(), "u1")
	if err != nil || after == 0 {
		t.Fatalf("after=%v err=%v", after, err)
	}
	if got := f.uiImage(t); got != "ui@1.0.0,proxy@1.0.0" {
		t.Fatalf("images = %s", got)
	}
}

func TestReconcileEndsWhenTheOperatorHasDecidedAboutTheUpdater(t *testing.T) {
	cases := map[string]struct {
		state   string
		message string
		wait    bool
	}{
		"pending":      {hearthrackv1beta1.UpdaterPending, "", true},
		"applying":     {hearthrackv1beta1.UpdaterApplying, "", true},
		"rolling back": {hearthrackv1beta1.UpdaterRollingBack, "", true},
		"ready":        {hearthrackv1beta1.UpdaterReady, "", false},
		"rolled back":  {hearthrackv1beta1.UpdaterRolledBack, "previous one is back", false},
		"failed":       {hearthrackv1beta1.UpdaterFailed, "was not updated", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
				updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{
					Phase: hearthrackv1beta1.UpdatePhaseApplying, FromVersion: "1.0.0",
					Updater: &hearthrackv1beta1.UpdaterStatus{To: newUpdaterImage, State: c.state}}))
			after, err := f.r.Reconcile(context.Background(), "u1")
			if err != nil {
				t.Fatal(err)
			}
			st := f.status(t)
			if c.wait {
				if after == 0 || st.Phase != hearthrackv1beta1.UpdatePhaseApplying {
					t.Fatalf("after=%v status=%+v", after, st)
				}
				return
			}
			// The other components are updated either way: a success, with the
			// reason when the updater itself was not.
			if st.Phase != hearthrackv1beta1.UpdatePhaseSucceeded || !strings.Contains(st.Message, c.message) {
				t.Fatalf("status=%+v", st)
			}
		})
	}
}

func TestAskForUpdaterNeverAsksOnARollback(t *testing.T) {
	rel := Release{Images: map[string]string{UpdaterComponent: newUpdaterImage}}
	if askForUpdater(Plan{Rollback: true}, rel, t0) != nil {
		t.Fatal("a rollback must leave the updater alone")
	}
	if got := askForUpdater(Plan{}, rel, t0); got == nil || got.RequestedAt == nil || got.State != hearthrackv1beta1.UpdaterPending {
		t.Fatalf("request = %+v", got)
	}
}

func TestReconcileGivesUpOnAnOperatorThatNeverSettlesTheUpdater(t *testing.T) {
	asked := metav1.NewTime(t0)
	f := newRecFixture(t, 1, release("1.0.0", true, nil), release("1.1.0", true, nil),
		updateReq("u1", t0, hearthrackv1beta1.HearthUpdateSpec{TargetVersion: "1.1.0"}, hearthrackv1beta1.HearthUpdateStatus{
			Phase: hearthrackv1beta1.UpdatePhaseApplying, FromVersion: "1.0.0",
			Updater: &hearthrackv1beta1.UpdaterStatus{To: newUpdaterImage, State: hearthrackv1beta1.UpdaterPending, RequestedAt: &asked}}))
	f.r.Now = func() time.Time { return t0.Add(updaterGiveUp + time.Minute) }
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	if st := f.status(t); st.Updater.State != hearthrackv1beta1.UpdaterFailed {
		t.Fatalf("status = %+v", st)
	}
	// The next pass ends the request: the other components are updated.
	if _, err := f.r.Reconcile(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	if st := f.status(t); st.Phase != hearthrackv1beta1.UpdatePhaseSucceeded || !strings.Contains(st.Message, "not updated") {
		t.Fatalf("status = %+v", st)
	}
}
