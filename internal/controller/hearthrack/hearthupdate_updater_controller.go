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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/updater"
)

const (
	// updaterDeployment and updaterContainer are the updater's own workload.
	updaterDeployment = "hearthrack-updater"
	updaterContainer  = "updater"
	// releaseSyncDeployment and releaseSyncContainer run cmd/release-sync,
	// which ships in the updater's image and follows it (see moveReleaseSync).
	releaseSyncDeployment = "hearthrack-release-sync"
	releaseSyncContainer  = "release-sync"
	// updaterReadyDeadline is how long the new updater has to become ready
	// before the operator puts the previous image back.
	updaterReadyDeadline = 5 * time.Minute
	// updaterStableFor is how long the new updater must stay ready before the
	// update is called done: a process that dies at its first reconcile is
	// ready for a few seconds first.
	updaterStableFor = time.Minute
	updaterPoll      = 5 * time.Second
)

// HearthUpdateUpdaterReconciler applies the updater's own update. The updater
// cannot: the process that drives an update would be replaced in the middle of
// it. So the updater asks (HearthUpdate.status.updater.to), this controller
// changes the image of the one Deployment, watches it become ready, and puts the
// previous image back if it does not. It is the operator's half of the cross
// supervision of spec section 4.1; the updater applies the operator.
//
// It only ever changes the image of the updater container, and of the
// release-sync container that ships in the same image, and only to a digest.
type HearthUpdateUpdaterReconciler struct {
	client.Client
	// Namespace is where the updater runs; requests elsewhere are ignored.
	Namespace string
	Now       func() time.Time
	// ReadyDeadline, StableFor and Poll default to the constants below; tests
	// shorten them.
	ReadyDeadline, StableFor, Poll time.Duration
}

func (r *HearthUpdateUpdaterReconciler) readyDeadline() time.Duration {
	if r.ReadyDeadline > 0 {
		return r.ReadyDeadline
	}
	return updaterReadyDeadline
}

func (r *HearthUpdateUpdaterReconciler) stableFor() time.Duration {
	if r.StableFor > 0 {
		return r.StableFor
	}
	return updaterStableFor
}

func (r *HearthUpdateUpdaterReconciler) poll() time.Duration {
	if r.Poll > 0 {
		return r.Poll
	}
	return updaterPoll
}

// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthupdates,verbs=get;list;watch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthreleases,verbs=get;list;watch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthupdates/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;patch

func (r *HearthUpdateUpdaterReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reconcile advances the updater's self-update by one step.
//
// The journal is the status: every state is written before the action it
// announces, so a restart of the operator at any point resumes, never repeats a
// step that was not asked for.
//
//	Pending     -> Applying (From and Since written, then the image changed)
//	Applying    -> Ready (rolled out and stable) | RollingBack (deadline)
//	RollingBack -> RolledBack (From put back)
func (r *HearthUpdateUpdaterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Namespace != r.Namespace {
		return ctrl.Result{}, nil
	}
	var upd hearthrackv1beta1.HearthUpdate
	if err := r.Get(ctx, req.NamespacedName, &upd); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	st := upd.Status.Updater
	if st == nil || updaterDecided(st.State) {
		return ctrl.Result{}, nil
	}
	if msg, err := r.refusal(ctx, &upd); err != nil {
		return ctrl.Result{}, err
	} else if msg != "" {
		return ctrl.Result{}, r.fail(ctx, &upd, msg)
	}

	var dep appsv1.Deployment
	key := types.NamespacedName{Namespace: r.Namespace, Name: updaterDeployment}
	if err := r.Get(ctx, key, &dep); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.fail(ctx, &upd, "this install has no "+updaterDeployment+" Deployment")
		}
		return ctrl.Result{}, err
	}
	idx := -1
	for i := range dep.Spec.Template.Spec.Containers {
		if dep.Spec.Template.Spec.Containers[i].Name == updaterContainer {
			idx = i
		}
	}
	if idx < 0 {
		return ctrl.Result{}, r.fail(ctx, &upd, "the "+updaterDeployment+" Deployment has no "+updaterContainer+" container")
	}
	current := dep.Spec.Template.Spec.Containers[idx].Image
	now := metav1.NewTime(r.now())
	wait := ctrl.Result{RequeueAfter: r.poll()}

	switch st.State {
	case "", hearthrackv1beta1.UpdaterPending:
		if current == st.To {
			if err := r.moveReleaseSync(ctx, st.To); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, r.setUpdater(ctx, &upd, func(s *hearthrackv1beta1.UpdaterStatus) {
				s.From = current
				s.State = hearthrackv1beta1.UpdaterReady
				s.Message = "the updater already runs this image"
			})
		}
		// Say what to go back to before anything is changed: a restart between
		// the two writes must still know it.
		if err := r.setUpdater(ctx, &upd, func(s *hearthrackv1beta1.UpdaterStatus) {
			s.From = current
			s.State = hearthrackv1beta1.UpdaterApplying
			s.Since = &now
		}); err != nil {
			return ctrl.Result{}, err
		}
		return wait, r.setImage(ctx, &dep, idx, st.To)

	case hearthrackv1beta1.UpdaterApplying:
		return r.applying(ctx, &upd, &dep, idx)

	case hearthrackv1beta1.UpdaterRollingBack:
		if current != st.From {
			if err := r.setImage(ctx, &dep, idx, st.From); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, r.setUpdater(ctx, &upd, func(s *hearthrackv1beta1.UpdaterStatus) {
			s.State = hearthrackv1beta1.UpdaterRolledBack
			s.Message = fmt.Sprintf("the new updater was not ready after %s: the previous image is back", r.readyDeadline())
		})
	}
	return ctrl.Result{}, nil
}

// refusal says why this request must not be acted on, "" when it may.
func (r *HearthUpdateUpdaterReconciler) refusal(ctx context.Context, upd *hearthrackv1beta1.HearthUpdate) (string, error) {
	if !updater.IsPinnedImage(upd.Status.Updater.To) {
		return "the updater image is not pinned by digest: refused", nil
	}
	// Only the newest request that still has an updater to apply acts: an older
	// one would put an obsolete image back.
	newer, err := r.newerRequestPending(ctx, upd)
	if err != nil || newer {
		return "replaced by a newer update", err
	}
	// What is asked must be what a verified release names: the updater's word is
	// not enough to make the operator install an image.
	ok, err := r.namedByVerifiedRelease(ctx, upd)
	if err != nil || !ok {
		return "the updater image is not the one a verified release of " + upd.Spec.TargetVersion + " names: refused", err
	}
	return "", nil
}

func (r *HearthUpdateUpdaterReconciler) fail(ctx context.Context, upd *hearthrackv1beta1.HearthUpdate, msg string) error {
	return r.setUpdater(ctx, upd, func(s *hearthrackv1beta1.UpdaterStatus) {
		s.State = hearthrackv1beta1.UpdaterFailed
		s.Message = msg
	})
}

// applying watches the new image until it is stable, or rolls it back.
func (r *HearthUpdateUpdaterReconciler) applying(ctx context.Context, upd *hearthrackv1beta1.HearthUpdate, dep *appsv1.Deployment, idx int) (ctrl.Result, error) {
	st := upd.Status.Updater
	current := dep.Spec.Template.Spec.Containers[idx].Image
	now := metav1.NewTime(r.now())
	wait := ctrl.Result{RequeueAfter: r.poll()}
	switch current {
	case st.From:
		// Cut short between the journal and the image: apply it now, with a
		// fresh deadline.
		if err := r.setUpdater(ctx, upd, func(s *hearthrackv1beta1.UpdaterStatus) { s.Since = &now }); err != nil {
			return ctrl.Result{}, err
		}
		return wait, r.setImage(ctx, dep, idx, st.To)
	case st.To:
	default:
		return ctrl.Result{}, r.fail(ctx, upd, "the "+updaterDeployment+" image was changed by someone else during the update: left as it is")
	}
	if healthy(dep) {
		if st.ReadySince == nil {
			return wait, r.setUpdater(ctx, upd, func(s *hearthrackv1beta1.UpdaterStatus) { s.ReadySince = &now })
		}
		if r.now().Sub(st.ReadySince.Time) >= r.stableFor() {
			if err := r.moveReleaseSync(ctx, st.To); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, r.setUpdater(ctx, upd, func(s *hearthrackv1beta1.UpdaterStatus) {
				s.State = hearthrackv1beta1.UpdaterReady
				s.Message = ""
			})
		}
		return wait, nil
	}
	if st.ReadySince != nil {
		// It was ready and no longer is: start counting again.
		return wait, r.setUpdater(ctx, upd, func(s *hearthrackv1beta1.UpdaterStatus) { s.ReadySince = nil })
	}
	if st.Since != nil && r.now().Sub(st.Since.Time) <= r.readyDeadline() {
		return wait, nil
	}
	if st.From == "" {
		return ctrl.Result{}, r.fail(ctx, upd, "the new updater did not become ready and the previous image is unknown: check the "+
			updaterDeployment+" Deployment by hand")
	}
	return wait, r.setUpdater(ctx, upd, func(s *hearthrackv1beta1.UpdaterStatus) {
		s.State = hearthrackv1beta1.UpdaterRollingBack
		s.Message = fmt.Sprintf("the new updater was not ready after %s", r.readyDeadline())
	})
}

func updaterDecided(state string) bool {
	switch state {
	case hearthrackv1beta1.UpdaterReady, hearthrackv1beta1.UpdaterRolledBack, hearthrackv1beta1.UpdaterFailed:
		return true
	}
	return false
}

// newerRequestPending: another request in this namespace, created later, still
// has an updater to apply.
func (r *HearthUpdateUpdaterReconciler) newerRequestPending(ctx context.Context, u *hearthrackv1beta1.HearthUpdate) (bool, error) {
	var l hearthrackv1beta1.HearthUpdateList
	if err := r.List(ctx, &l, client.InNamespace(r.Namespace)); err != nil {
		return false, err
	}
	for i := range l.Items {
		o := &l.Items[i]
		if o.Name == u.Name || o.Status.Updater == nil || updaterDecided(o.Status.Updater.State) {
			continue
		}
		if u.CreationTimestamp.Before(&o.CreationTimestamp) ||
			(u.CreationTimestamp.Equal(&o.CreationTimestamp) && u.Name < o.Name) {
			return true, nil
		}
	}
	return false, nil
}

// namedByVerifiedRelease: the image asked for is the updater image of the
// verified release this request targets.
func (r *HearthUpdateUpdaterReconciler) namedByVerifiedRelease(ctx context.Context, u *hearthrackv1beta1.HearthUpdate) (bool, error) {
	var l hearthrackv1beta1.HearthReleaseList
	if err := r.List(ctx, &l, client.InNamespace(r.Namespace)); err != nil {
		return false, err
	}
	for i := range l.Items {
		fr := &l.Items[i]
		if fr.Spec.Version == u.Spec.TargetVersion && fr.Status.Verified && !fr.Spec.Revoked {
			return fr.Spec.Images[updater.UpdaterComponent] == u.Status.Updater.To, nil
		}
	}
	return false, nil
}

// healthy is true once the Deployment's newest ReplicaSet is the only one and
// every wanted replica is ready and available. No replica wanted is not healthy.
func healthy(d *appsv1.Deployment) bool {
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	s := d.Status
	return want > 0 && s.ObservedGeneration >= d.Generation &&
		s.UpdatedReplicas == want && s.Replicas == want && s.ReadyReplicas == want && s.AvailableReplicas >= want
}

// moveReleaseSync puts release-sync on the image the updater now runs, before
// the update is called Ready (a decided request is never looked at again, so a
// move after it would be lost to a restart). release-sync parses and checks
// release manifests with the updater's code: left on the image it was installed
// with, it would keep that release's rules (schema, checks) forever, whatever
// later releases change. It moves only once the new updater has
// proved stable, so a roll-back never has to touch it. An install without
// release-sync is not an error: it is a separate kustomize target.
func (r *HearthUpdateUpdaterReconciler) moveReleaseSync(ctx context.Context, image string) error {
	var d appsv1.Deployment
	if err := r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: releaseSyncDeployment}, &d); err != nil {
		return client.IgnoreNotFound(err)
	}
	for i := range d.Spec.Template.Spec.Containers {
		if d.Spec.Template.Spec.Containers[i].Name == releaseSyncContainer {
			if d.Spec.Template.Spec.Containers[i].Image == image {
				return nil
			}
			return r.setImage(ctx, &d, i, image)
		}
	}
	return nil
}

// setImage changes the image of one container and nothing else.
func (r *HearthUpdateUpdaterReconciler) setImage(ctx context.Context, d *appsv1.Deployment, idx int, image string) error {
	base := d.DeepCopy()
	d.Spec.Template.Spec.Containers[idx].Image = image
	return r.Patch(ctx, d, client.StrategicMergeFrom(base))
}

func (r *HearthUpdateUpdaterReconciler) setUpdater(ctx context.Context, u *hearthrackv1beta1.HearthUpdate, mut func(*hearthrackv1beta1.UpdaterStatus)) error {
	base := u.DeepCopy()
	mut(u.Status.Updater)
	return r.Status().Patch(ctx, u, client.MergeFrom(base))
}

// SetupWithManager registers the controller.
func (r *HearthUpdateUpdaterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hearthrackv1beta1.HearthUpdate{}).
		Named("hearthupdate-updater-self").
		Complete(r)
}
