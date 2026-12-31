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

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// storageResyncInterval is how often an entry's capacity and claim counts
// are refreshed. Capacity is polled, not watched: no backend in this lot
// sends an event when a pool fills up.
const storageResyncInterval = 2 * time.Minute

// HearthStorageReconciler keeps a HearthStorage entry's status current.
//
// It creates nothing destructive and deletes nothing at all. In particular
// it never deletes a PersistentVolume or a PersistentVolumeClaim, in any
// branch: an entry is a description of where volumes may live, and removing
// the description must never remove the volumes.
type HearthStorageReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// CephHealth reads the Ceph cluster's health and the reasons behind it.
	// It is a function field rather than a direct client call so the test can
	// drive it without a rook CRD in envtest, and so a cluster with no rook at
	// all is a nil field rather than a permanent error.
	CephHealth func(ctx context.Context) (health string, reasons []string, err error)

	// CephCapacity reports the pool's raw bytes and the replication factor
	// that divides them. Usable is never read from the cluster directly:
	// Ceph reports raw, and raw is what gets mistaken for usable. Same
	// function-field seam as CephHealth, and for the same reason: testable
	// without rook's CRDs, and a cluster with no rook at all is a nil field
	// rather than a permanent error.
	CephCapacity func(ctx context.Context, storageClassName string) (rawBytes, usedBytes uint64, replication int32, err error)
	// CephPlacement reads pools' min_size and CRUSH rule and OSDs' CRUSH
	// weight from the ceph-mgr dashboard (internal/cephmgr). It never
	// fails nor blocks: an unreadable dashboard is a State, nil means no
	// read has completed yet. A refused account is kept in the
	// hearthrack-ceph-dashboard-state Secret, not in this status.
	// A nil field leaves status.cephPlacement unset.
	CephPlacement func(ctx context.Context) *hearthrackv1beta1.CephPlacement
}

// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthstorages,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthstorages/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthstorages/finalizers,verbs=update
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch;create
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch
// +kubebuilder:rbac:groups=ceph.rook.io,resources=cephclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=ceph.rook.io,resources=cephblockpools,verbs=get;list;watch
// The ceph-mgr account's refusal state (internal/cephmgr/refusal.go): get and
// update on that one Secret, which the deployment manifests create empty —
// no create verb, since resourceNames cannot restrict a create.
// +kubebuilder:rbac:groups="",namespace=hearthrack-system,resources=secrets,resourceNames=hearthrack-ceph-dashboard-state,verbs=get;update

func (r *HearthStorageReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var fs hearthrackv1beta1.HearthStorage
	if err := r.Get(ctx, req.NamespacedName, &fs); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	base := fs.DeepCopy()

	fs.Status.Shared = hearthrackv1beta1.SharedForType(fs.Spec.Type)
	fs.Status.ObservedGeneration = fs.Generation

	adopted, err := r.reconcileClass(ctx, &fs)
	if err != nil {
		return ctrl.Result{}, err
	}
	fs.Status.Adopted = adopted

	claims, err := r.countClaims(ctx, fs.Spec.StorageClassName)
	if err != nil {
		return ctrl.Result{}, err
	}
	fs.Status.Claims = claims

	r.reconcileCapacity(ctx, &fs)
	r.reconcilePlacement(ctx, &fs)

	fs.Status.Phase = r.reconcileHealth(ctx, &fs)

	r.reconcileAvailability(&fs)

	if err := r.Status().Patch(ctx, &fs, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, fmt.Errorf("patching HearthStorage status: %w", err)
	}
	return ctrl.Result{RequeueAfter: storageResyncInterval}, nil
}

// reconcileClass returns whether this entry's StorageClass is an adopted
// one -- that is, one Hearthrack does not control.
//
// An adopted class gets no owner reference: an owned object is
// garbage-collected with its owner, and adopting a class means explicitly
// not taking that power over it. A class Hearthrack creates does get one, so an
// entry cleans up exactly what it made.
func (r *HearthStorageReconciler) reconcileClass(ctx context.Context, fs *hearthrackv1beta1.HearthStorage) (bool, error) {
	var sc storagev1.StorageClass
	err := r.Get(ctx, types.NamespacedName{Name: fs.Spec.StorageClassName}, &sc)
	switch {
	case err == nil:
		// The class exists, and what gets reported is a fact about the
		// object, not a repetition of what the spec asked for. The two come
		// apart: admission only validates adoption when the class name
		// changes, so an entry that created its own class can have
		// adoptExisting flipped false -> true afterwards without any
		// re-validation. The class still carries this entry's
		// ownerReference and is still garbage-collected with it, while
		// spec.AdoptExisting now says the opposite -- and status.adopted,
		// the screen's badge and this type's documentation all promise an
		// adopted entry "owns nothing and deletes nothing". Reading
		// ownership off the fetched class is what keeps that promise true:
		// adopted means exactly "Hearthrack does not control this class".
		return !metav1.IsControlledBy(&sc, fs), nil
	case !apierrors.IsNotFound(err):
		return false, fmt.Errorf("reading StorageClass %q: %w", fs.Spec.StorageClassName, err)
	}

	provisioner, ok := provisionerFor(fs.Spec.Type)
	if !ok {
		return false, fmt.Errorf("no provisioner known for type %q", fs.Spec.Type)
	}
	created := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: fs.Spec.StorageClassName},
		Provisioner: provisioner,
	}
	if err := ctrl.SetControllerReference(fs, created, r.Scheme); err != nil {
		return false, fmt.Errorf("setting owner on StorageClass: %w", err)
	}
	if err := r.Create(ctx, created); err != nil && !apierrors.IsAlreadyExists(err) {
		return false, fmt.Errorf("creating StorageClass %q: %w", fs.Spec.StorageClassName, err)
	}
	return false, nil
}

func provisionerFor(t string) (string, bool) {
	switch t {
	case "ceph-rbd":
		return "rook-ceph.rbd.csi.ceph.com", true
	case "ceph-bucket":
		return "rook-ceph.ceph.rook.io/bucket", true
	case "local-path":
		return "rancher.io/local-path", true
	default:
		return "", false
	}
}

// countClaims reports how many PVCs provision from this entry's class and
// how many of them carry the usage label. The gap between the two is the
// number the screens display: enforcement is opt-in per object, so an
// entry with many claims and no labels is the normal state, not a fault.
func (r *HearthStorageReconciler) countClaims(ctx context.Context, className string) (*hearthrackv1beta1.ClaimCounts, error) {
	var pvcs corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &pvcs); err != nil {
		return nil, fmt.Errorf("listing PersistentVolumeClaims: %w", err)
	}

	counts := &hearthrackv1beta1.ClaimCounts{}
	for i := range pvcs.Items {
		pvc := &pvcs.Items[i]
		if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != className {
			continue
		}
		counts.Total++
		if _, ok := pvc.Labels[hearthrackv1beta1.UsageLabel]; ok {
			counts.Labelled++
		}
	}
	return counts, nil
}

// reconcileCapacity populates status.capacity for ceph-* entries.
//
// Usable and Used are both derived from the pool's replication factor --
// never copied from the raw figures directly. Ceph reports raw, and raw is
// what gets mistaken for usable: the park's capacity incident came from
// reading raw numbers on a pool whose replication divided them by three,
// and that is exactly what a fallback here would reproduce while looking
// correct.
//
// bytesTotal and bytesUsed come from the same status.ceph.capacity block
// and are therefore in the same unit, so dividing only one of them puts
// two incomparable numbers on one line: the screen renders
// "${used} used of ${usable} usable (raw ${raw})", and 1.5Ti of raw use on
// a 3.6Ti three-way pool would read "1.5Ti used of 1.2Ti usable" -- used
// exceeding usable, which is the raw/usable confusion this lot exists to
// remove, restated in a shorter sentence.
//
// Usable is raw / replication over the whole cluster's raw bytes: it
// ignores the device classes the pool's CRUSH rule selects, and an
// erasure-coded pool's replication is unknown (see readCephCapacity in
// cmd/main.go). The pool's max_avail, on the console's Pools table, is
// Ceph's own figure.
//
// When the replication factor is not known (zero, negative, or simply not
// resolvable for this entry's class), Usable AND Used are both left empty
// -- an undivided Used beside a missing Usable is the same lie. Raw, which
// is independent of any one class's replication, is still reported.
//
// A capacity lookup that errors, a local-path entry, or a nil CephCapacity
// field all leave status.capacity exactly as this reconcile found it: the
// same "not knowing is not health" rule reconcileHealth's CheckFailed
// branch follows. A capacity failure must never fail the reconcile, and
// must never flip an otherwise-Ready entry.
func (r *HearthStorageReconciler) reconcileCapacity(ctx context.Context, fs *hearthrackv1beta1.HearthStorage) {
	if !strings.HasPrefix(fs.Spec.Type, "ceph-") || r.CephCapacity == nil {
		return
	}

	rawBytes, usedBytes, replication, err := r.CephCapacity(ctx, fs.Spec.StorageClassName)
	if err != nil {
		return
	}

	capacity := &hearthrackv1beta1.StorageCapacity{
		Raw: bytesToQuantityString(rawBytes),
	}
	if replication >= 1 {
		capacity.Usable = bytesToQuantityString(rawBytes / uint64(replication))
		capacity.Used = bytesToQuantityString(usedBytes / uint64(replication))
	}
	fs.Status.Capacity = capacity
}

// reconcilePlacement sets status.cephPlacement on ceph-* entries. A failed
// read (Error or AuthRefused) that carries no lists keeps the lists already
// in status — typically after a manager restart, when the reader has no
// last good read in memory — so an outage never blanks weights that were
// known, and the state and message still say the read failed.
// NotConfigured does clear them: the account was removed on purpose, and
// figures nobody can refresh any more are not kept on screen. A nil result
// (no read has completed yet; the reader never blocks) leaves the status
// as it is.
func (r *HearthStorageReconciler) reconcilePlacement(ctx context.Context, fs *hearthrackv1beta1.HearthStorage) {
	if !strings.HasPrefix(fs.Spec.Type, "ceph-") || r.CephPlacement == nil {
		return
	}
	p := r.CephPlacement(ctx)
	if p == nil {
		return
	}
	failed := p.State == podStateError || p.State == "AuthRefused"
	if prev := fs.Status.CephPlacement; prev != nil && failed && len(p.Pools) == 0 && len(p.OSDs) == 0 {
		p.Pools, p.OSDs, p.CollectedAt = prev.Pools, prev.OSDs, prev.CollectedAt
	}
	fs.Status.CephPlacement = p
}

// bytesToQuantityString renders a byte count as a Kubernetes quantity
// string (e.g. "1.2Ti"), not a raw integer -- the form every other
// capacity figure in the cluster is already displayed in.
func bytesToQuantityString(bytes uint64) string {
	return resource.NewQuantity(int64(bytes), resource.BinarySI).String()
}

// reconcileHealth returns the entry's phase and sets its Healthy condition.
//
// Only ceph-* entries have a cluster-wide health to report. A local-path
// entry stays Unknown: claiming Ready would assert something nothing
// measured, and this lot exists because of checks that passed for reasons
// other than the ones they named.
func (r *HearthStorageReconciler) reconcileHealth(ctx context.Context, fs *hearthrackv1beta1.HearthStorage) string {
	if !strings.HasPrefix(fs.Spec.Type, "ceph-") || r.CephHealth == nil {
		return "Unknown"
	}

	health, reasons, err := r.CephHealth(ctx)
	if err != nil {
		// A health check that could not run leaves the phase Unknown and
		// says why. It never reports Ready: not knowing is not health.
		meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
			Type: "Healthy", Status: metav1.ConditionUnknown, Reason: "CheckFailed",
			Message:            fmt.Sprintf("could not read Ceph health: %v", err),
			ObservedGeneration: fs.Generation,
		})
		return "Unknown"
	}

	if health == "HEALTH_OK" {
		meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
			Type: "Healthy", Status: metav1.ConditionTrue, Reason: "CephHealthOK",
			Message: health, ObservedGeneration: fs.Generation,
		})
		return conditionTypeReady
	}

	msg := health
	if len(reasons) > 0 {
		msg = fmt.Sprintf("%s: %s", health, strings.Join(reasons, "; "))
	}
	meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
		Type: "Healthy", Status: metav1.ConditionFalse, Reason: "CephDegraded",
		Message: msg, ObservedGeneration: fs.Generation,
	})
	return "Degraded"
}

// reconcileAvailability says where this entry can be used. An empty
// spec.nodes means everywhere; a non-empty one names the nodes, and the
// condition carries the list so a screen can render it without re-deriving
// the rule.
func (r *HearthStorageReconciler) reconcileAvailability(fs *hearthrackv1beta1.HearthStorage) {
	avail := "all nodes"
	if len(fs.Spec.Nodes) > 0 {
		avail = strings.Join(fs.Spec.Nodes, ", ")
	}
	meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
		Type: "Available", Status: metav1.ConditionTrue, Reason: "Declared",
		Message: avail, ObservedGeneration: fs.Generation,
	})
}

func (r *HearthStorageReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hearthrackv1beta1.HearthStorage{}).
		Named("hearthstorage").
		Complete(r)
}
