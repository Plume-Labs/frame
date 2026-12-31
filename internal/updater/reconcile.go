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
	"fmt"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// stateReady is a component that finished its step and passed its health gate.
const stateReady = "Ready"

// WorkCluster is what the reconciler needs of the cluster: the executor's two
// calls plus a read of what runs now.
type WorkCluster interface {
	Cluster
	Running(ctx context.Context) ([]Running, error)
	Unready(ctx context.Context) (int, error)
}

// Reconciler turns one HearthUpdate into an outcome written on its status. It
// trusts HearthRelease.status.verified and never sets it: the signature check
// belongs to the code that creates releases, and the RBAC keeps everything else
// from writing that field.
type Reconciler struct {
	Client    client.Client
	Cluster   WorkCluster
	Namespace string
	// Activity reports what the cluster is doing besides the update itself
	// (jobs, installs, OSD replacements). Unready components are added here.
	Activity func(ctx context.Context) (Activity, error)
	Now      func() time.Time
}

// stepApplyingUpdater is the step shown while the operator applies the
// updater's own image.
const stepApplyingUpdater = "Applying updater"

// Reconcile handles one request. A request that is already decided is left
// alone; one that waits behind another update returns a delay to retry after.
func (r *Reconciler) Reconcile(ctx context.Context, name string) (time.Duration, error) {
	var upd hearthrackv1beta1.HearthUpdate
	key := types.NamespacedName{Namespace: r.Namespace, Name: name}
	if err := r.Client.Get(ctx, key, &upd); err != nil {
		return 0, client.IgnoreNotFound(err)
	}
	switch upd.Status.Phase {
	case hearthrackv1beta1.UpdatePhaseSucceeded, hearthrackv1beta1.UpdatePhaseRolledBack,
		hearthrackv1beta1.UpdatePhaseRefused, hearthrackv1beta1.UpdatePhaseFailed:
		return 0, nil
	case hearthrackv1beta1.UpdatePhaseApplying:
		if upd.Status.Updater != nil {
			// Everything this process applies is done: what is left is the
			// updater's own image, which the operator applies. A restart of
			// this process (it is the thing being replaced) lands here.
			return r.waitForUpdater(ctx, &upd)
		}
	case hearthrackv1beta1.UpdatePhaseRollingBack:
		// A revert cut short by a restart cannot be resumed with certainty which
		// image each component holds: say so instead of guessing.
		return 0, r.finish(ctx, &upd, hearthrackv1beta1.UpdatePhaseFailed,
			"the updater stopped during a revert: check each component's image and ready state by hand")
	}

	all, err := r.list(ctx)
	if err != nil {
		return 0, err
	}
	resuming := upd.Status.Phase == hearthrackv1beta1.UpdatePhaseApplying
	for i := range all {
		o := &all[i]
		if o.Name == upd.Name {
			continue
		}
		if isActive(o.Status.Phase) || updaterBusy(o) {
			return 30 * time.Second, nil // one update at a time, the updater's own included
		}
		// The oldest pending request goes first.
		if !resuming && isWaiting(o.Status.Phase) && older(o, &upd) {
			return 30 * time.Second, nil
		}
	}

	releases, err := r.releases(ctx)
	if err != nil {
		return 0, err
	}
	running, err := r.Cluster.Running(ctx)
	if err != nil {
		return 0, err
	}

	in := Input{
		Request:  Request{TargetVersion: upd.Spec.TargetVersion, Rollback: upd.Spec.Rollback, Force: upd.Spec.Force},
		Running:  running,
		Releases: releases,
	}
	var resume *State
	if resuming {
		// Our own earlier steps made some components differ and some unready:
		// plan from what ran before the update, and let the journal say what is
		// already done.
		from, ok := releases[upd.Status.FromVersion]
		if !ok {
			return 0, r.finish(ctx, &upd, hearthrackv1beta1.UpdatePhaseFailed,
				fmt.Sprintf("cannot resume: the starting version %q is not a known release", upd.Status.FromVersion))
		}
		in.Current = upd.Status.FromVersion
		in.Running = runningFrom(from, running)
		resume = &State{Applied: appliedFrom(&upd)}
		in.Previous = r.previousFor(all, in.Current)
	} else {
		in.Current = DetectCurrent(running, releases)
		in.Previous = r.previousFor(all, in.Current)
		act, err := r.activity(ctx)
		if err != nil {
			return 0, err
		}
		in.Activity = act
	}

	plan := BuildPlan(in)
	if plan.Refusal != nil && resuming {
		// The update is half done: "Refused" would tell the console nothing was
		// touched. Say what is true and leave the decision to a person.
		return 0, r.finish(ctx, &upd, hearthrackv1beta1.UpdatePhaseFailed,
			"the update was interrupted and cannot resume ("+plan.Refusal.Code+": "+plan.Refusal.Message+"): check each component's image and ready state by hand")
	}
	if onlyTheUpdaterChanges(plan, resuming, releases[plan.Target]) {
		return r.startWithUpdaterOnly(ctx, &upd, plan, in.Current, releases[plan.Target])
	}
	if plan.Refusal != nil {
		return 0, r.finish(ctx, &upd, hearthrackv1beta1.UpdatePhaseRefused,
			plan.Refusal.Code+": "+plan.Refusal.Message)
	}

	if !resuming {
		now := metav1.NewTime(r.now())
		upd.Status.Phase = hearthrackv1beta1.UpdatePhaseApplying
		upd.Status.FromVersion = in.Current
		upd.Status.StartedAt = &now
		upd.Status.Components = componentStatuses(plan, nil, "")
		if err := r.Client.Status().Update(ctx, &upd); err != nil {
			return 0, err
		}
	}

	j := &statusJournal{r: r, key: key, plan: plan}
	final := Execute(ctx, plan, r.Cluster, j, resume)
	if final.Phase == PhaseApplying {
		// Interrupted (the updater is stopping): leave the journal as it is, a
		// restart resumes from it.
		return 5 * time.Second, nil
	}
	if req := askForUpdater(plan, releases[plan.Target], r.now()); final.Phase == PhaseSucceeded && req != nil {
		// Not finished yet: the updater's own image is still to be applied. The
		// request and "still applying" are one write, so the operator never starts
		// on the updater while this update reads as done.
		return 10 * time.Second, r.awaitUpdater(ctx, key, plan, final, req)
	}
	return 0, r.finish(ctx, &upd, mapPhase(final.Phase), final.Message)
}

// onlyTheUpdaterChanges: nothing for this process to apply, but the release
// names an updater image: a release whose only change is the updater.
func onlyTheUpdaterChanges(p Plan, resuming bool, rel Release) bool {
	return p.Refusal != nil && p.Refusal.Code == RefusedNothingToChange && !resuming && askForUpdater(p, rel, time.Time{}) != nil
}

func (r *Reconciler) startWithUpdaterOnly(ctx context.Context, upd *hearthrackv1beta1.HearthUpdate, p Plan, current string, rel Release) (time.Duration, error) {
	now := metav1.NewTime(r.now())
	upd.Status.Phase = hearthrackv1beta1.UpdatePhaseApplying
	upd.Status.FromVersion = current
	upd.Status.StartedAt = &now
	upd.Status.Step = stepApplyingUpdater
	upd.Status.Updater = askForUpdater(p, rel, r.now())
	return 10 * time.Second, r.Client.Status().Update(ctx, upd)
}

func (r *Reconciler) awaitUpdater(ctx context.Context, key types.NamespacedName, p Plan, final State, req *hearthrackv1beta1.UpdaterStatus) error {
	ctx = context.WithoutCancel(ctx)
	var cur hearthrackv1beta1.HearthUpdate
	if err := r.Client.Get(ctx, key, &cur); err != nil {
		return err
	}
	base := cur.DeepCopy()
	cur.Status.Step = stepApplyingUpdater
	cur.Status.Components = componentStatuses(p, final.Applied, "")
	cur.Status.Updater = req
	return r.Client.Status().Patch(ctx, &cur, client.MergeFrom(base))
}

// waitForUpdater ends the update once the operator has decided about the
// updater's own image. The other components are updated either way, so a new
// updater that did not become ready is a success with a message, not a failure.
// updaterGiveUp bounds the wait for the operator: its own limits (five minutes
// to be ready, one to be stable) with a wide margin.
const updaterGiveUp = 20 * time.Minute

func (r *Reconciler) giveUpOnUpdater(u *hearthrackv1beta1.UpdaterStatus) bool {
	switch u.State {
	case hearthrackv1beta1.UpdaterReady, hearthrackv1beta1.UpdaterRolledBack, hearthrackv1beta1.UpdaterFailed:
		return false
	}
	return u.RequestedAt != nil && r.now().Sub(u.RequestedAt.Time) > updaterGiveUp
}

func (r *Reconciler) waitForUpdater(ctx context.Context, upd *hearthrackv1beta1.HearthUpdate) (time.Duration, error) {
	u := upd.Status.Updater
	if r.giveUpOnUpdater(u) {
		// Written on its own, with a lock: if the operator has just moved the
		// request on, its write wins and this one is refused.
		base := upd.DeepCopy()
		u.State = hearthrackv1beta1.UpdaterFailed
		u.Message = "the operator did not settle the updater's image in time"
		return 10 * time.Second, r.Client.Status().Patch(ctx, upd, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
	}
	switch u.State {
	case hearthrackv1beta1.UpdaterReady:
		return 0, r.finish(ctx, upd, hearthrackv1beta1.UpdatePhaseSucceeded, "")
	case hearthrackv1beta1.UpdaterRolledBack:
		return 0, r.finish(ctx, upd, hearthrackv1beta1.UpdatePhaseSucceeded,
			"the other components are updated; the new updater did not become ready and the previous one is back")
	case hearthrackv1beta1.UpdaterFailed:
		return 0, r.finish(ctx, upd, hearthrackv1beta1.UpdatePhaseSucceeded,
			"the other components are updated; the updater itself was not updated: "+u.Message)
	}
	return 10 * time.Second, nil
}

// askForUpdater is the request to the operator to apply the updater image the
// release names, nil when it names none. The updater cannot apply it itself:
// the process that drives the update would be replaced in the middle of it.
//
// A rollback never asks: the request names no version for the operator to check
// the image against, and an updater from before this mechanism could not resume
// it. The updater stays at the newer image, which is built to read what the
// older components wrote (spec section 4.4).
func askForUpdater(p Plan, rel Release, now time.Time) *hearthrackv1beta1.UpdaterStatus {
	img := rel.Images[UpdaterComponent]
	if img == "" || p.Rollback {
		return nil
	}
	at := metav1.NewTime(now)
	return &hearthrackv1beta1.UpdaterStatus{To: img, State: hearthrackv1beta1.UpdaterPending, RequestedAt: &at}
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) activity(ctx context.Context) (Activity, error) {
	var a Activity
	if r.Activity != nil {
		var err error
		if a, err = r.Activity(ctx); err != nil {
			return Activity{}, err
		}
	}
	n, err := r.Cluster.Unready(ctx)
	if err != nil {
		return Activity{}, err
	}
	a.UnreadyComponents += n
	return a, nil
}

func (r *Reconciler) list(ctx context.Context) ([]hearthrackv1beta1.HearthUpdate, error) {
	var l hearthrackv1beta1.HearthUpdateList
	if err := r.Client.List(ctx, &l, client.InNamespace(r.Namespace)); err != nil {
		return nil, err
	}
	sort.Slice(l.Items, func(i, j int) bool { return older(&l.Items[i], &l.Items[j]) })
	return l.Items, nil
}

func older(a, b *hearthrackv1beta1.HearthUpdate) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}

// updaterBusy: the operator is still replacing the updater for this request.
func updaterBusy(u *hearthrackv1beta1.HearthUpdate) bool {
	s := u.Status.Updater
	switch {
	case s == nil, s.State == hearthrackv1beta1.UpdaterReady, s.State == hearthrackv1beta1.UpdaterRolledBack,
		s.State == hearthrackv1beta1.UpdaterFailed:
		return false
	}
	return true
}

func isActive(p string) bool {
	return p == hearthrackv1beta1.UpdatePhaseApplying || p == hearthrackv1beta1.UpdatePhaseRollingBack
}

// isWaiting: not started. Verifying is never written by this updater (the
// signature is checked when a release is created), so it counts as not started.
func isWaiting(p string) bool {
	return p == "" || p == hearthrackv1beta1.UpdatePhasePending || p == hearthrackv1beta1.UpdatePhaseVerifying
}

func (r *Reconciler) releases(ctx context.Context) (map[string]Release, error) {
	var l hearthrackv1beta1.HearthReleaseList
	if err := r.Client.List(ctx, &l, client.InNamespace(r.Namespace)); err != nil {
		return nil, err
	}
	out := map[string]Release{}
	for _, fr := range l.Items {
		out[fr.Spec.Version] = Release{
			Version:        fr.Spec.Version,
			Images:         fr.Spec.Images,
			MinFrom:        fr.Spec.MinFrom,
			RollbackSafeTo: fr.Spec.RollbackSafeTo,
			Revoked:        fr.Spec.Revoked,
			Verified:       fr.Status.Verified,
		}
	}
	return out, nil
}

// previousFor is the version an install ran before it reached `current`: the
// start of the latest successful, non-rollback update that ended on it. After a
// rollback there is no earlier version to offer.
func (r *Reconciler) previousFor(all []hearthrackv1beta1.HearthUpdate, current string) string {
	for i := len(all) - 1; i >= 0; i-- {
		u := all[i]
		if u.Status.Phase != hearthrackv1beta1.UpdatePhaseSucceeded {
			continue
		}
		if u.Spec.Rollback {
			return ""
		}
		if u.Spec.TargetVersion == current {
			return u.Status.FromVersion
		}
		return ""
	}
	return ""
}

// DetectCurrent names the release whose images the running workloads carry. A
// release matches when none of its images is contradicted by the cluster and at
// least one is confirmed; if several match equally, nothing is guessed.
func DetectCurrent(running []Running, releases map[string]Release) string {
	img := map[string]string{}
	for _, r := range running {
		img[r.Component] = r.Image
	}
	best, bestN := "", 0
	tie := false
	for v, rel := range releases {
		n, ok := 0, true
		for c, want := range rel.Images {
			have, present := img[c]
			if !present {
				continue
			}
			if have != want {
				ok = false
				break
			}
			n++
		}
		if !ok || n == 0 {
			continue
		}
		switch {
		case n > bestN:
			best, bestN, tie = v, n, false
		case n == bestN:
			tie = true
		}
	}
	if tie {
		return ""
	}
	return best
}

// runningFrom is what ran before the update: the starting release's images for
// the components that run in this install.
func runningFrom(from Release, now []Running) []Running {
	var out []Running
	for _, r := range now {
		if img, ok := from.Images[r.Component]; ok {
			out = append(out, Running{Component: r.Component, Image: img})
		} else {
			out = append(out, r)
		}
	}
	return out
}

func appliedFrom(u *hearthrackv1beta1.HearthUpdate) []string {
	var out []string
	for _, c := range u.Status.Components {
		if c.State == stateReady {
			out = append(out, c.Name)
		}
	}
	return out
}

func mapPhase(p string) string {
	switch p {
	case PhaseSucceeded:
		return hearthrackv1beta1.UpdatePhaseSucceeded
	case PhaseRolledBack:
		return hearthrackv1beta1.UpdatePhaseRolledBack
	}
	return hearthrackv1beta1.UpdatePhaseFailed
}

func componentStatuses(p Plan, applied []string, inStep string) []hearthrackv1beta1.UpdateComponentStatus {
	done := map[string]bool{}
	for _, a := range applied {
		done[a] = true
	}
	out := make([]hearthrackv1beta1.UpdateComponentStatus, 0, len(p.Steps))
	for _, s := range p.Steps {
		st := "Pending"
		switch {
		case done[s.Component]:
			st = stateReady
		case s.Component == inStep:
			st = "Applying"
		}
		out = append(out, hearthrackv1beta1.UpdateComponentStatus{Name: s.Component, From: s.From, To: s.To, State: st})
	}
	return out
}

// finish writes the end of a request. It runs even when the caller's context
// has ended: an outcome that is known must not be lost.
func (r *Reconciler) finish(ctx context.Context, upd *hearthrackv1beta1.HearthUpdate, phase, msg string) error {
	ctx = context.WithoutCancel(ctx)
	var cur hearthrackv1beta1.HearthUpdate
	if err := r.Client.Get(ctx, client.ObjectKeyFromObject(upd), &cur); err != nil {
		return err
	}
	base := cur.DeepCopy()
	now := metav1.NewTime(r.now())
	cur.Status.Phase = phase
	cur.Status.Step = ""
	cur.Status.Message = truncate(msg, 1024)
	cur.Status.FinishedAt = &now
	for i := range cur.Status.Components {
		c := &cur.Status.Components[i]
		switch {
		case phase == hearthrackv1beta1.UpdatePhaseSucceeded:
			c.State = stateReady
		case phase == hearthrackv1beta1.UpdatePhaseRolledBack && c.State != "Pending":
			c.State = "RolledBack"
		case phase == hearthrackv1beta1.UpdatePhaseFailed && c.State == "Applying":
			c.State = PhaseFailed // same word, a component state
		}
	}
	return r.Client.Status().Patch(ctx, &cur, client.MergeFrom(base))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// statusJournal writes the executor's progress on the HearthUpdate's status.
type statusJournal struct {
	r    *Reconciler
	key  types.NamespacedName
	plan Plan
}

func (j *statusJournal) Record(ctx context.Context, s State) error {
	var cur hearthrackv1beta1.HearthUpdate
	if err := j.r.Client.Get(ctx, j.key, &cur); err != nil {
		return err
	}
	// Only our own live update may be written: a read that is behind, or a
	// request already decided, must not be dragged back to Applying.
	switch cur.Status.Phase {
	case hearthrackv1beta1.UpdatePhaseApplying, hearthrackv1beta1.UpdatePhaseRollingBack:
	default:
		return fmt.Errorf("the update is %q, not in progress: refusing to write progress", cur.Status.Phase)
	}
	base := cur.DeepCopy()
	switch s.Phase {
	case PhaseApplying:
		cur.Status.Phase = hearthrackv1beta1.UpdatePhaseApplying
	case PhaseRollingBack:
		cur.Status.Phase = hearthrackv1beta1.UpdatePhaseRollingBack
	}
	switch {
	case s.Step == "":
		cur.Status.Step = ""
	case s.Phase == PhaseRollingBack:
		cur.Status.Step = truncate("Reverting "+s.Step, 200)
	default:
		cur.Status.Step = truncate("Applying "+s.Step, 200)
	}
	if s.Phase == PhaseApplying || s.Phase == PhaseSucceeded {
		cur.Status.Components = componentStatuses(j.plan, s.Applied, s.Step)
	}
	if s.Message != "" {
		cur.Status.Message = truncate(s.Message, 1024)
	}
	// A merge patch, not an update: it carries no resourceVersion, so a cached
	// read that is one write behind cannot turn into a conflict.
	return j.r.Client.Status().Patch(ctx, &cur, client.MergeFrom(base))
}
