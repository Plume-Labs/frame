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

package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// conditionCompletionRecorded tracks whether the completion marker — the
// record that lets a later resume tell "finished but lost its status
// write" apart from "died mid-gesture" (R15) — was itself written
// successfully. Its own failure says nothing about the disk (R16): the
// destructive work already succeeded, so this condition can be False on an
// otherwise Ready object.
const conditionCompletionRecorded = "CompletionRecorded"

// The two terminal HearthDiskClaim phases.
const (
	diskClaimPhaseReady  = "Ready"
	diskClaimPhaseFailed = "Failed"
)

// observationMaxAge is how old the agent's disk report may be and still
// authorise a destructive act. The agent reports every 30 seconds; five
// minutes is ten missed reports, which is a node that has stopped talking.
//
// This is deliberately not configurable. A knob here is a knob that gets
// widened the one time someone is in a hurry.
const observationMaxAge = 5 * time.Minute

// Wiper performs the destructive work on the node and records that it did.
// The marker it writes lives on the machine, not in this process: in the
// previous lot a manager restart replayed an entire destructive sequence
// because the only record that it had already run was process-local. That
// was reproduced, not supposed.
type Wiper interface {
	// ReadMarker returns the claim UID recorded for this disk on this
	// machine (or "" if none) and whether that claim was recorded complete.
	// The claim UID alone only ever meant "started": without the completion
	// half, a claim that fully succeeded and then merely lost its status
	// write is indistinguishable from one whose manager died mid-gesture,
	// and both would fail closed forever demanding a manual disk inspection
	// that a completed claim never needed.
	ReadMarker(ctx context.Context, machine, byIDPath string) (claimUID string, complete bool, err error)
	// Claim writes the started marker and then does the destructive work.
	Claim(ctx context.Context, machine, byIDPath, claimUID, destination string) error
	// MarkComplete records that the destructive work finished. Called after
	// Claim returns successfully and before the phase is recorded Ready, so
	// that a lost Ready status write can still be told apart from a claim
	// that never finished.
	MarkComplete(ctx context.Context, machine, byIDPath, claimUID string) error
}

type HearthDiskClaimReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	Wiper  Wiper
}

// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthdiskclaims,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthdiskclaims/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthdiskclaims/finalizers,verbs=update

func (r *HearthDiskClaimReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var c hearthrackv1beta1.HearthDiskClaim
	if err := r.Get(ctx, req.NamespacedName, &c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// A terminal phase is terminal. Re-running means a new object.
	if c.Status.Phase == diskClaimPhaseReady || c.Status.Phase == diskClaimPhaseFailed {
		return ctrl.Result{}, nil
	}

	// Identity first: guards 1 and 2, plus the half of guard 3 without which
	// no disk can be named at all. Nothing here is destructive, and nothing
	// below may destroy anything until the disk this claim names has been
	// positively identified.
	m, disk, err := r.identify(ctx, &c)
	if err != nil {
		return ctrl.Result{}, r.fail(ctx, &c, err.Error())
	}

	// GUARD 4: the marker is read from the machine, never from memory. It is
	// read and written against disk.Path — the observed path that survived
	// the join and every guard above — never c.Spec.ByIDPath, which is an
	// unvalidated string from the spec. By this point guard 1's path/serial
	// cross-check guarantees the two are equal, but the destructive call
	// must not depend on that guard remaining intact to be safe: disk.Path
	// is what ties the call to a disk that was actually observed.
	//
	// The marker is read BEFORE the freshness and occupancy guards, and that
	// ordering is the whole point. Those two guards gate the destructive
	// call; they cannot gate the resume, because a successful claim is
	// exactly what makes them refuse. After a ceph-osd claim the node agent
	// reports the disk's occupancy as ceph-osd or lvm-pv (internal/agent's
	// occupancyOf), so a second reconcile of a claim that fully succeeded —
	// a manager restart that lost the Ready status write — would die on
	// "disk ... is ceph-osd; a claim destroys data and only proceeds on a
	// free disk" and turn a success into a Failed that blames the disk.
	// Reading a marker destroys nothing; the destructive path below still
	// runs the full set of guards when no marker of ours exists.
	claimUID := string(c.UID)
	existing, complete, err := r.Wiper.ReadMarker(ctx, c.Spec.MachineRef.Name, disk.Path)
	if err != nil {
		// R14: a transient read failure on a destructive object must not be
		// terminal. Requeue instead of failing closed permanently — unlike
		// guard 1-3's refusals, this is not a statement that the claim is
		// unsafe, only that the node could not be asked right now.
		return ctrl.Result{}, fmt.Errorf("reading the claim marker on %s: %w", c.Spec.MachineRef.Name, err)
	}
	if existing == claimUID {
		if complete {
			// The destructive work finished on an earlier pass, but that
			// pass's own succeed() status write was lost — a plain
			// controller-runtime conflict, not a sign anything went wrong.
			// MarkComplete is the record that distinguishes this from the
			// "died mid-gesture" case below. The message matches the primary
			// success path's, destination and all, so a resumed claim reads
			// the same as a fresh one.
			//
			// CompletionRecorded is set True here for the same reason it is
			// set on the primary path: this branch is only reachable because
			// complete is true, so the record demonstrably exists. Leaving
			// the condition absent would make absence mean both "recorded"
			// and "never asked", which destroys its meaning everywhere else
			// — including the False case it exists to contrast with.
			return ctrl.Result{}, r.succeed(ctx, &c, claimUID,
				fmt.Sprintf("%s claimed for %s", disk.Path, c.Spec.Destination),
				metav1.Condition{
					Type:    conditionCompletionRecorded,
					Status:  metav1.ConditionTrue,
					Reason:  "Recorded",
					Message: "the completion record was read back from the machine on resume",
				})
		}
		// The started marker means only that: started, never confirmed
		// finished. This branch is only reachable when the phase is
		// non-terminal, which means the manager died (or the previous
		// attempt's cleanup failed) somewhere between writing the marker and
		// recording completion. Nobody can know from here whether the disk
		// is intact, so this is a refusal, not a resume.
		return ctrl.Result{}, r.fail(ctx, &c,
			fmt.Sprintf("this claim already began claiming %s and its completion is unconfirmed "+
				"(the manager may have restarted, or a previous attempt's cleanup failed); "+
				"the disk must be inspected before any retry", disk.Path))
	}
	if existing != "" {
		return ctrl.Result{}, r.fail(ctx, &c,
			fmt.Sprintf("disk %s already carries claim marker %q; a second claim on a claimed disk is refused",
				disk.Path, existing))
	}

	// No marker of ours, and none of anyone else's: this reconcile is about
	// to destroy data. The guards that only a destructive act needs run
	// here, immediately before the only call that destroys anything.
	if err := r.authoriseDestruction(m, disk); err != nil {
		return ctrl.Result{}, r.fail(ctx, &c, err.Error())
	}

	if err := r.setPhase(ctx, &c, "Claiming", claimUID, fmt.Sprintf("claiming %s", disk.Path)); err != nil {
		return ctrl.Result{}, err
	}

	// GUARD 5: the error from the destructive call is returned, never
	// swallowed. A phase does not become Ready because the failure happened
	// after the useful work.
	if err := r.Wiper.Claim(ctx, c.Spec.MachineRef.Name, disk.Path, claimUID, c.Spec.Destination); err != nil {
		if serr := r.setPhase(ctx, &c, "Claiming", claimUID,
			fmt.Sprintf("claim of %s did not complete cleanly: %v", disk.Path, err)); serr != nil {
			return ctrl.Result{}, serr
		}
		return ctrl.Result{}, fmt.Errorf("claiming %s on %s: %w", disk.Path, c.Spec.MachineRef.Name, err)
	}

	// R15/R16: record completion before Ready, so a lost Ready status write
	// is still told apart from a claim that never finished. A failure here
	// does NOT requeue and does NOT fail closed — ruling R16: guard 5
	// refuses Ready on a failure of the destructive gesture itself, because
	// the disk may then be in a bad state; a failure to write the
	// completion record says nothing about the disk, only that the
	// bookkeeping is missing, and the destructive work already succeeded.
	// Returning the error here would just requeue into a resume that reads
	// "started, not complete" and fails closed forever — rebuilding the
	// exact incident R15 removed, on a claim that actually finished. So the
	// phase still becomes Ready; the gap is made legible in the message and
	// in the CompletionRecorded condition, and a later resume on that
	// machine (should the phase itself somehow be lost too) still reads
	// "not complete" and refuses. That refusal is the correct side to fail
	// on, and the reason is not that the object still says Ready — in the
	// very case this record was invented for, the status write is what
	// failed, and the object then says nothing at all. It is that with no
	// completion record on the machine, "finished but lost its status
	// write" and "died mid-gesture" are indistinguishable from here, and
	// the only safe reading of an indistinguishable pair is the one that
	// asks a human to look at the disk.
	msg := fmt.Sprintf("%s claimed for %s", disk.Path, c.Spec.Destination)
	cond := metav1.Condition{
		Type:    conditionCompletionRecorded,
		Status:  metav1.ConditionTrue,
		Reason:  "Recorded",
		Message: "the completion record was written on the machine",
	}
	if err := r.Wiper.MarkComplete(ctx, c.Spec.MachineRef.Name, disk.Path, claimUID); err != nil {
		msg = fmt.Sprintf("%s claimed for %s; the completion record could not be written: %v",
			disk.Path, c.Spec.Destination, err)
		cond.Status = metav1.ConditionFalse
		cond.Reason = "MarkerWriteFailed"
		cond.Message = err.Error()
	}

	return ctrl.Result{}, r.succeed(ctx, &c, claimUID, msg, cond)
}

// identify establishes which disk, on which machine, this claim names, and
// nothing else. It runs guards 1 and 2 in full, plus the half of guard 3
// that a claim cannot do without: a machine whose agent never reported has
// no observed disk to name.
//
// It is deliberately separate from authoriseDestruction. Identity is what
// every branch needs — including the marker read, which must address the
// observed path rather than the spec's string. The guards that say "this
// disk may be destroyed right now" are the ones that must not run before
// the marker, because a completed claim is exactly what makes them refuse.
//
// Every branch that cannot positively identify the disk is a refusal: not
// knowing is not an authorisation.
func (r *HearthDiskClaimReconciler) identify(ctx context.Context, c *hearthrackv1beta1.HearthDiskClaim) (*hearthrackv1beta1.HearthMachine, *hearthrackv1beta1.ObservedDisk, error) {
	// GUARD 1, first half: an empty serial matches nothing, because two
	// empty strings are equal and that is how a disk gets wiped with no
	// confirmation.
	if strings.TrimSpace(c.Spec.Serial) == "" {
		return nil, nil, fmt.Errorf("spec.serial is empty: the retyped serial is the confirmation, and an empty one confirms nothing")
	}

	// GUARD 2: an sdX path names a different disk on every boot.
	if !strings.HasPrefix(c.Spec.ByIDPath, "/dev/disk/by-id/") {
		return nil, nil, fmt.Errorf("spec.byIDPath %q is not under /dev/disk/by-id: sdX ordering changes across boots", c.Spec.ByIDPath)
	}

	var m hearthrackv1beta1.HearthMachine
	if err := r.Get(ctx, types.NamespacedName{Name: c.Spec.MachineRef.Name, Namespace: c.Namespace}, &m); err != nil {
		return nil, nil, fmt.Errorf("reading HearthMachine %q: %v", c.Spec.MachineRef.Name, err)
	}

	// GUARD 3, the half that gets forgotten: a machine whose agent has never
	// reported authorises nothing — and names nothing either, which is why
	// this half belongs to identity rather than to authoriseDestruction.
	// There is no observed path to read a marker against.
	if m.Status.Storage == nil || m.Status.Storage.ObservedAt == nil {
		return nil, nil, fmt.Errorf("machine %q has never reported its disks: not knowing is not an authorisation", m.Name)
	}

	// GUARD 1, second half: the retyped serial must match exactly one
	// observed disk, and it must be the same disk the path names. Two
	// disks answering to the same non-empty serial is not an identity —
	// the claim cannot say which one it destroys, so an ambiguous match
	// refuses just as a missing one does.
	var matches []*hearthrackv1beta1.ObservedDisk
	for i := range m.Status.Storage.Observed {
		d := &m.Status.Storage.Observed[i]
		if d.SerialNumber != "" && d.SerialNumber == c.Spec.Serial {
			matches = append(matches, d)
		}
	}
	if len(matches) > 1 {
		return nil, nil, fmt.Errorf("serial %q matches %d disks on machine %q; refusing an ambiguous claim",
			c.Spec.Serial, len(matches), m.Name)
	}
	if len(matches) == 0 {
		return nil, nil, fmt.Errorf("no disk with serial %q is reported on machine %q", c.Spec.Serial, m.Name)
	}
	d := matches[0]
	if d.Path != c.Spec.ByIDPath {
		return nil, nil, fmt.Errorf("serial %q is at %s on %s, not at the requested %s",
			c.Spec.Serial, d.Path, m.Name, c.Spec.ByIDPath)
	}
	return &m, d, nil
}

// authoriseDestruction runs the two guards that authorise destruction
// rather than establish identity: the report's freshness and the disk's
// occupancy. Both are about the disk's state right now, so both belong
// immediately before the destructive call and after the marker read — a
// disk that a completed claim of ours turned into an OSD is no longer
// free, and reading that as a reason to refuse a resume converts a success
// into a Failed that blames the disk.
func (r *HearthDiskClaimReconciler) authoriseDestruction(m *hearthrackv1beta1.HearthMachine, d *hearthrackv1beta1.ObservedDisk) error {
	// GUARD 3, the freshness half: a machine that reported too long ago
	// authorises nothing. An unchanged report is rewritten every minute or so
	// (storage.AgentRepublishAfter), a changed one on the 30 s tick it changes.
	if age := time.Since(m.Status.Storage.ObservedAt.Time); age > observationMaxAge {
		return fmt.Errorf("machine %q's disk report is stale (%s old, limit %s)", m.Name, age.Truncate(time.Second), observationMaxAge)
	}
	// GUARD 3, the occupancy half: fail closed on anything but free.
	if d.Occupancy != "free" {
		return fmt.Errorf("disk %s is %s; a claim destroys data and only proceeds on a free disk", d.Path, d.Occupancy)
	}
	return nil
}

// setPhase mutates the phase and any given conditions together and patches
// once. Conditions must be set here rather than by mutating
// c.Status.Conditions before calling setPhase: base is captured at the top
// of this function, so a mutation made before the call would already be
// reflected in both base and the post-mutation object, and the diff
// client.MergeFrom(base) sends would silently omit it.
func (r *HearthDiskClaimReconciler) setPhase(ctx context.Context, c *hearthrackv1beta1.HearthDiskClaim, phase, claimUID, msg string, conditions ...metav1.Condition) error {
	base := c.DeepCopy()
	now := metav1.Now()
	c.Status.Phase = phase
	c.Status.PhaseSince = &now
	c.Status.ClaimUID = claimUID
	c.Status.Message = msg
	for _, cond := range conditions {
		cond.ObservedGeneration = c.Generation
		meta.SetStatusCondition(&c.Status.Conditions, cond)
	}
	return r.Status().Patch(ctx, c, client.MergeFrom(base))
}

func (r *HearthDiskClaimReconciler) fail(ctx context.Context, c *hearthrackv1beta1.HearthDiskClaim, msg string) error {
	return r.setPhase(ctx, c, diskClaimPhaseFailed, c.Status.ClaimUID, msg)
}

func (r *HearthDiskClaimReconciler) succeed(ctx context.Context, c *hearthrackv1beta1.HearthDiskClaim, claimUID, msg string, conditions ...metav1.Condition) error {
	return r.setPhase(ctx, c, diskClaimPhaseReady, claimUID, msg, conditions...)
}

func (r *HearthDiskClaimReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hearthrackv1beta1.HearthDiskClaim{}).
		Named("hearthdiskclaim").
		Complete(r)
}
