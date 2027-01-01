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
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // the schedule's zone, from the binary: the image has no zone database

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// ZFSScrubReconciler plans the ZFS scrubs StorageHealthPolicy.spec.scrub
// asks for: one node at a time, cluster-wide, started inside the window.
//
// It never runs anything on a node. It writes a request timestamp onto the
// Node (hearthrackv1beta1.ZFSScrubRequestedAnnotation); the node agent starts the
// scrub on the pools it reads itself and acknowledges
// (internal/agent/zfsscrub.go). The scrub's progress and result come back
// through the agent's storage read on the node's HearthMachine
// (status.storage.local.zfs), the same read T-1's ScrubErrors check judges.
//
// It polls rather than watching Nodes and HearthMachines: the agent rewrites
// every HearthMachine's status each tick, and a scrub plan measured in days
// has no use for a reconcile every few seconds.
type ZFSScrubReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	// APIReader reads the Nodes straight from the API server. The plan's one
	// guarantee is that no two nodes hold a request, and a cache that has not
	// yet seen the request it wrote two minutes ago would hand out a second
	// one. nil falls back to Client (tests whose client is not cached).
	APIReader client.Reader
	// Now is the clock (tests); nil means time.Now.
	Now func() time.Time
}

const (
	// zfsScrubPoll is how often the plan is re-read.
	zfsScrubPoll = 2 * time.Minute
	// zfsScrubAckTimeout is how long the agent has to take a request.
	zfsScrubAckTimeout = 10 * time.Minute
	// zfsScrubReadTimeout is how long, after the agent started a scrub, the
	// controller waits for a storage read dated after that start. Past it the
	// agent has stopped reporting, and the lock is released rather than held
	// on a node nobody hears from.
	zfsScrubReadTimeout = 30 * time.Minute
	// zfsScrubRetryAfterFailure is how long a node whose request failed is
	// left alone.
	zfsScrubRetryAfterFailure = 24 * time.Hour
	// zfsScrubFreshRead is how old a node's ZFS read may be for the node to
	// be picked. The agent reads every 30 s; a read older than this is a
	// node that stopped reporting (powered off, agent down) before any
	// request, and asking it would only fail and lock the plan on a node
	// nobody hears from. It also absorbs some skew between the agent's
	// clock, which dates the read, and the controller's.
	zfsScrubFreshRead = 10 * time.Minute
)

// +kubebuilder:rbac:groups=hearthrack.com,resources=storagehealthpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthmachines,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

func (r *ZFSScrubReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *ZFSScrubReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reconcile reads the policy, the nodes and their machines, and applies the
// plan's node patches.
func (r *ZFSScrubReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	if req.Name != hearthrackv1beta1.StorageHealthPolicyName {
		return ctrl.Result{}, nil
	}
	var policy hearthrackv1beta1.StorageHealthPolicy
	if err := r.Get(ctx, types.NamespacedName{Name: req.Name}, &policy); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	var nodes corev1.NodeList
	if err := r.reader().List(ctx, &nodes); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing nodes: %w", err)
	}
	var machines hearthrackv1beta1.HearthMachineList
	if err := r.List(ctx, &machines); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing HearthMachines: %w", err)
	}
	zfsOf := map[string]*hearthrackv1beta1.ZFSStatus{}
	for i := range machines.Items {
		m := &machines.Items[i]
		if m.Spec.NodeRef != "" && m.Status.Storage != nil && m.Status.Storage.Local != nil {
			zfsOf[m.Spec.NodeRef] = &m.Status.Storage.Local.ZFS
		}
	}
	in := make([]scrubNode, 0, len(nodes.Items))
	for i := range nodes.Items {
		n := &nodes.Items[i]
		in = append(in, scrubNode{Name: n.Name, Labels: n.Labels, Annotations: n.Annotations, ZFS: zfsOf[n.Name]})
	}

	steps, err := planScrubs(policy.Spec.Scrub, in, r.now())
	if err != nil {
		r.Recorder.Event(&policy, corev1.EventTypeWarning, "ScrubScheduleInvalid", err.Error())
	}
	for _, s := range steps {
		if s.Node == "" {
			// An event with no node patch: a plan that is only waiting.
			r.Recorder.Event(&policy, s.EventType, s.Reason, s.Event)
			continue
		}
		if err := r.patchNode(ctx, s); err != nil {
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				// The agent acknowledged in between, or the node left: the
				// next pass plans from what is there now.
				log.Info("scrub step skipped, node changed", "node", s.Node, "error", err.Error())
				continue
			}
			return ctrl.Result{}, err
		}
		if s.Event != "" {
			r.Recorder.Event(&policy, s.EventType, s.Reason, s.Event)
		}
	}
	return ctrl.Result{RequeueAfter: zfsScrubPoll}, nil
}

func (r *ZFSScrubReconciler) patchNode(ctx context.Context, s scrubStep) error {
	var node corev1.Node
	if err := r.reader().Get(ctx, types.NamespacedName{Name: s.Node}, &node); err != nil {
		return err
	}
	// The plan was made from the annotations it read; a node whose scrub
	// annotations moved since (the agent acknowledged, a human cleared one)
	// is left for the next pass, which reads the new ones. Read from the API
	// server, like the plan's list, then written under its resourceVersion.
	for _, k := range scrubAnnotations {
		if node.Annotations[k] != s.Seen[k] {
			return apierrors.NewConflict(corev1.Resource("nodes"), s.Node, fmt.Errorf("annotation %s moved", k))
		}
	}
	base := node.DeepCopy()
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	maps.Copy(node.Annotations, s.Set)
	for _, k := range s.Remove {
		delete(node.Annotations, k)
	}
	return r.Patch(ctx, &node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// SetupWithManager sets up the controller with the Manager.
func (r *ZFSScrubReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hearthrackv1beta1.StorageHealthPolicy{}).
		Named("zfsscrub").
		Complete(r)
}

// Pool health a scrub runs under, and the step reasons (also the events').
const (
	poolOnline   = "ONLINE"
	poolDegraded = "DEGRADED"

	reasonScrubRequested = "ScrubRequested"
	reasonScrubCompleted = "ScrubCompleted"
	reasonScrubFailed    = "ScrubFailed"
	reasonScrubSettled   = "ScrubSettled"
	reasonScrubWaiting   = "ScrubWaiting"
)

// scrubAnnotations is every annotation of the protocol.
var scrubAnnotations = []string{
	hearthrackv1beta1.ZFSScrubRequestedAnnotation,
	hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation,
	hearthrackv1beta1.ZFSScrubStartedAtAnnotation,
	hearthrackv1beta1.ZFSScrubCompletedAnnotation,
	hearthrackv1beta1.ZFSScrubFailedAnnotation,
	hearthrackv1beta1.ZFSScrubUnsettledAnnotation,
}

// scrubNode is what the plan knows of one node.
type scrubNode struct {
	Name        string
	Labels      map[string]string
	Annotations map[string]string
	// ZFS is the node's HearthMachine's read; nil when no machine claims the
	// node or the agent has not read it yet.
	ZFS *hearthrackv1beta1.ZFSStatus
}

// scrubStep is one node patch, with the annotations it was planned from.
type scrubStep struct {
	Node      string
	Seen      map[string]string
	Set       map[string]string
	Remove    []string
	EventType string
	Reason    string
	Event     string
}

// scanning reports whether a pool of zfs is being scrubbed or resilvered.
// The scan line is zpool's own ("scrub in progress since …").
func scanning(zfs *hearthrackv1beta1.ZFSStatus) bool {
	if zfs == nil {
		return false
	}
	return slices.ContainsFunc(zfs.Pools, func(p hearthrackv1beta1.ZPool) bool {
		return strings.Contains(p.Scan, "in progress")
	})
}

// blocking reports whether a node keeps every other node from being asked:
// a pool scanning, a ZFS read that failed (its lists are empty, so a
// resilver there would not show), or a failed request not yet settled.
func blocking(n scrubNode) bool {
	if scanning(n.ZFS) || (n.ZFS != nil && n.ZFS.State == hearthrackv1beta1.StackError) {
		return true
	}
	return unsettled(n)
}

// stuckBlock says why n keeps every other node from being asked in a way that
// may never resolve by itself: its ZFS read fails, a failed request is still
// unsettled, or the scan its last read shows comes from a read too old to be
// a scan still running (a node switched off mid-scrub). A pool scanning on a
// recent read is progress, not stuck.
func stuckBlock(n scrubNode, now time.Time) (string, bool) {
	live := scanning(n.ZFS) && n.ZFS.ReadAt != nil && now.Sub(n.ZFS.ReadAt.Time) < zfsScrubFreshRead
	switch {
	case live:
		return "", false
	case n.ZFS != nil && n.ZFS.State == hearthrackv1beta1.StackError:
		return "its ZFS read fails", true
	case unsettled(n):
		return "a failed scrub request is not settled by a fresh read", true
	case scanning(n.ZFS) && (n.ZFS.ReadAt == nil || now.Sub(n.ZFS.ReadAt.Time) >= zfsScrubFreshRead):
		return "its last read showed a scan, and no read has come since", true
	}
	return "", false
}

// unsettled reports whether a failed request may still have a scrub running
// on the node: the failure released the request, not the pools. It holds
// until the agent publishes a complete read dated after the last read seen
// at the failure (the same clock, the agent's) that shows no scan.
func unsettled(n scrubNode) bool {
	raw, ok := n.Annotations[hearthrackv1beta1.ZFSScrubUnsettledAnnotation]
	if !ok {
		return false
	}
	if n.ZFS == nil || n.ZFS.State != hearthrackv1beta1.StackPresent || n.ZFS.ReadAt == nil {
		return true
	}
	// Equal, not After: a busy read keeps the ReadAt it had, and any other
	// read is newer. After would hold the lock until the agent's clock
	// caught up with a stamp recorded before NTP set it back.
	if seen, ok := parseStamp(raw); ok && n.ZFS.ReadAt.Equal(&metav1.Time{Time: seen}) {
		return true
	}
	return scanning(n.ZFS)
}

// scrubDateSlack absorbs the host's time zone: zpool prints the completion
// date in local time, without a zone, so it is read as UTC and compared with
// the widest negative offset (UTC-12) plus a margin: only a zone behind UTC
// can make a finished scrub look older than its start.
const scrubDateSlack = 13 * time.Hour

// finished reports whether every scrubbable pool's scan line is a completed
// scrub ("scrub repaired … with N errors on <date>") that ended after
// startedAt: a line left by an earlier scrub is not this one's end. A date
// that cannot be read is taken as recent, the line being zpool's own.
func finished(zfs *hearthrackv1beta1.ZFSStatus, startedAt time.Time) bool {
	found := false
	for _, p := range zfs.Pools {
		if p.Health != poolOnline && p.Health != poolDegraded {
			continue
		}
		if !strings.Contains(p.Scan, "scrub repaired") {
			return false
		}
		if done, ok := scrubDoneAt(p.Scan); ok && done.Before(startedAt.Add(-scrubDateSlack)) {
			return false
		}
		found = true
	}
	return found
}

// scrubDoneAt reads the date zpool prints after "errors on", as UTC.
func scrubDoneAt(scan string) (time.Time, bool) {
	_, date, ok := strings.Cut(scan, " errors on ")
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse("Mon Jan _2 15:04:05 2006", strings.TrimSpace(strings.SplitN(date, ";", 2)[0]))
	return t, err == nil
}

// scrubbable reports whether the agent would find a pool to scrub, on a
// node that is reporting now: a recent complete read (no pool left out of
// the list, which the agent would not scrub).
func scrubbable(zfs *hearthrackv1beta1.ZFSStatus, now time.Time) bool {
	return zfs != nil && zfs.State == hearthrackv1beta1.StackPresent &&
		zfs.ReadAt != nil && now.Sub(zfs.ReadAt.Time) < zfsScrubFreshRead &&
		zfs.PoolsOmitted == 0 &&
		slices.ContainsFunc(zfs.Pools, func(p hearthrackv1beta1.ZPool) bool {
			return p.Health == poolOnline || p.Health == poolDegraded
		})
}

func parseStamp(v string) (time.Time, bool) {
	if v == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	return t, err == nil
}

func seenOf(n scrubNode) map[string]string {
	seen := map[string]string{}
	for _, k := range scrubAnnotations {
		if v, ok := n.Annotations[k]; ok {
			seen[k] = v
		}
	}
	return seen
}

// inScrubWindow reports whether now falls in the start window.
func inScrubWindow(s *hearthrackv1beta1.ZFSScrubSchedule, now time.Time) (bool, error) {
	tzName := s.TimeZone
	if tzName == "" {
		tzName = "UTC"
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return false, fmt.Errorf("scrub timeZone %q: %w", tzName, err)
	}
	start := s.WindowStart
	if start == "" {
		start = "02:00"
	}
	at, err := time.Parse("15:04", start)
	if err != nil {
		return false, fmt.Errorf("scrub windowStart %q: %w", start, err)
	}
	hours := s.WindowHours
	if hours <= 0 {
		hours = 4
	}
	local := now.In(loc)
	minutes := local.Hour()*60 + local.Minute()
	since := (minutes - (at.Hour()*60 + at.Minute()) + 24*60) % (24 * 60)
	return since < int(hours)*60, nil
}

// planScrubs decides the node patches of one pass. In-flight requests are
// concluded first, whatever the schedule now says (a request outlives a
// selector edit); a new request is issued only when no node holds one, no
// pool anywhere is being scanned, and now is in the window.
func planScrubs(s *hearthrackv1beta1.ZFSScrubSchedule, nodes []scrubNode, now time.Time) ([]scrubStep, error) {
	var steps []scrubStep
	locked := false
	for _, n := range nodes {
		if _, ok := n.Annotations[hearthrackv1beta1.ZFSScrubUnsettledAnnotation]; ok && !unsettled(n) {
			steps = append(steps, scrubStep{
				Node: n.Name, Seen: seenOf(n), Remove: []string{hearthrackv1beta1.ZFSScrubUnsettledAnnotation},
				EventType: corev1.EventTypeNormal, Reason: reasonScrubSettled,
				Event: fmt.Sprintf("node %s: a fresh read shows no scrub left running after the failure", n.Name),
			})
			continue
		}
		if n.Annotations[hearthrackv1beta1.ZFSScrubRequestedAnnotation] == "" {
			continue
		}
		if step, ok := concludeScrub(n, now); ok {
			steps = append(steps, step)
		} else {
			locked = true
		}
	}
	// A node concluded in this pass is not asked again in the same pass: the
	// next one, minutes later, plans from the annotations just written.
	if s == nil || locked || len(steps) > 0 {
		return steps, nil
	}
	if slices.ContainsFunc(nodes, blocking) {
		// Held, with no scrub of Hearthrack's own in flight. A pool really
		// scanning is progress; the other holds can last for ever without a
		// word, so while the window is open the plan names the node.
		if open, err := inScrubWindow(s, now); err == nil && open && s.NodeSelector != nil {
			for _, n := range nodes {
				if why, stuck := stuckBlock(n, now); stuck {
					steps = append(steps, scrubStep{
						EventType: corev1.EventTypeWarning, Reason: reasonScrubWaiting,
						Event: fmt.Sprintf("node %s holds back every scrub: %s", n.Name, why),
					})
					break
				}
			}
		}
		return steps, nil
	}
	open, err := inScrubWindow(s, now)
	if err != nil || !open || s.NodeSelector == nil {
		return steps, err
	}
	pick, ok, err := nextScrub(s, nodes, now)
	if err != nil || !ok {
		return steps, err
	}
	return append(steps, scrubStep{
		Node: pick.Name, Seen: seenOf(pick),
		Set:       map[string]string{hearthrackv1beta1.ZFSScrubRequestedAnnotation: now.UTC().Format(time.RFC3339Nano)},
		EventType: corev1.EventTypeNormal, Reason: reasonScrubRequested,
		Event: fmt.Sprintf("node %s: scrub requested", pick.Name),
	}), nil
}

// concludeScrub ends the request n holds, when it can be ended: the scrub
// finished, or the request failed. false means it is still in flight, which
// holds the cluster-wide lock.
func concludeScrub(n scrubNode, now time.Time) (scrubStep, bool) {
	clear := []string{hearthrackv1beta1.ZFSScrubRequestedAnnotation, hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation, hearthrackv1beta1.ZFSScrubStartedAtAnnotation}
	fail := func(why string) (scrubStep, bool) {
		set := map[string]string{hearthrackv1beta1.ZFSScrubFailedAnnotation: now.UTC().Format(time.RFC3339Nano)}
		// The scrub may be running all the same (started, then the agent
		// went silent): the cluster-wide lock stays until a read after this
		// one says otherwise. "none" when there was no read at all.
		set[hearthrackv1beta1.ZFSScrubUnsettledAnnotation] = "none"
		if n.ZFS != nil && n.ZFS.ReadAt != nil {
			set[hearthrackv1beta1.ZFSScrubUnsettledAnnotation] = n.ZFS.ReadAt.UTC().Format(time.RFC3339Nano)
		}
		return scrubStep{
			Node: n.Name, Seen: seenOf(n), Remove: clear, Set: set,
			EventType: corev1.EventTypeWarning, Reason: reasonScrubFailed,
			Event: fmt.Sprintf("node %s: %s; not asked again for %s", n.Name, why, zfsScrubRetryAfterFailure),
		}, true
	}
	raw := n.Annotations[hearthrackv1beta1.ZFSScrubRequestedAnnotation]
	requested, ok := parseStamp(raw)
	if !ok {
		return fail("unreadable scrub request " + raw)
	}
	if n.Annotations[hearthrackv1beta1.ZFSScrubAcknowledgedAnnotation] != raw {
		if now.Sub(requested) > zfsScrubAckTimeout {
			return fail(fmt.Sprintf("the agent did not start the scrub within %s (see its log)", zfsScrubAckTimeout))
		}
		return scrubStep{}, false
	}
	startedAt, ok := parseStamp(n.Annotations[hearthrackv1beta1.ZFSScrubStartedAtAnnotation])
	if !ok {
		return fail("acknowledged with no readable start time")
	}
	// A read that failed (error) has empty lists, and a busy one carries the
	// last complete read: neither says the scrub ended.
	fresh := n.ZFS != nil && n.ZFS.State == hearthrackv1beta1.StackPresent &&
		n.ZFS.ReadAt != nil && n.ZFS.ReadAt.After(startedAt)
	switch {
	case fresh && !scanning(n.ZFS) && !finished(n.ZFS, startedAt):
		// Stopped (`zpool scrub -s`), paused, or no scrub at all: recorded
		// as a failure, so the interval does not restart on a scrub that
		// never ran to the end.
		return fail("the scrub ended without completing on every pool (stopped or paused?)")
	case fresh && !scanning(n.ZFS):
		return scrubStep{
			Node: n.Name, Seen: seenOf(n), Remove: clear,
			Set:       map[string]string{hearthrackv1beta1.ZFSScrubCompletedAnnotation: now.UTC().Format(time.RFC3339Nano)},
			EventType: corev1.EventTypeNormal, Reason: reasonScrubCompleted,
			Event: fmt.Sprintf("node %s: scrub finished; ScrubErrors on its HearthMachine carries the result", n.Name),
		}, true
	case !fresh && now.Sub(requested) > zfsScrubAckTimeout+zfsScrubReadTimeout:
		// Measured from the request, the controller's own clock: the start
		// is the agent's, and a skew between the two must not fail it early.
		return fail(fmt.Sprintf("no storage read since the scrub started (requested %s ago)", now.Sub(requested).Round(time.Minute)))
	}
	return scrubStep{}, false
}

// nextScrub picks the due node: selected, reporting, with a pool to scrub, not failed
// in the last day, its last completed scrub older than the interval. Never
// scrubbed by Hearthrack comes first, then the oldest, then by name.
func nextScrub(s *hearthrackv1beta1.ZFSScrubSchedule, nodes []scrubNode, now time.Time) (scrubNode, bool, error) {
	sel, err := metav1.LabelSelectorAsSelector(s.NodeSelector)
	if err != nil {
		return scrubNode{}, false, fmt.Errorf("scrub nodeSelector: %w", err)
	}
	days := s.IntervalDays
	if days <= 0 {
		days = 30 // the CRD's default, for an object written before it
	}
	interval := time.Duration(days) * 24 * time.Hour
	type candidate struct {
		node scrubNode
		last time.Time // zero when never completed
	}
	var due []candidate
	for _, n := range nodes {
		if !sel.Matches(labels.Set(n.Labels)) || !scrubbable(n.ZFS, now) {
			continue
		}
		if failed, ok := parseStamp(n.Annotations[hearthrackv1beta1.ZFSScrubFailedAnnotation]); ok && now.Sub(failed) < zfsScrubRetryAfterFailure {
			continue
		}
		last, ok := parseStamp(n.Annotations[hearthrackv1beta1.ZFSScrubCompletedAnnotation])
		if ok && now.Sub(last) < interval {
			continue
		}
		due = append(due, candidate{node: n, last: last})
	}
	if len(due) == 0 {
		return scrubNode{}, false, nil
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].last.Equal(due[j].last) {
			return due[i].last.Before(due[j].last)
		}
		return due[i].node.Name < due[j].node.Name
	})
	return due[0].node, true, nil
}
