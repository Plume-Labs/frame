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

package v1beta1

import (
	"context"
	"fmt"
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// nolint:unused
var hearthjoblog = logf.Log.WithName("hearthjob-resource")

var knownPipelines = map[string]bool{
	"training-dag":         true,
	"inference-dag":        true,
	"speculative-decoding": true,
}

// SetupHearthJobWebhookWithManager registers the webhook for HearthJob in the manager.
func SetupHearthJobWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &hearthrackv1beta1.HearthJob{}).
		WithValidator(&HearthJobCustomValidator{Client: mgr.GetClient()}).
		WithDefaulter(&HearthJobCustomDefaulter{}).
		Complete()
}

// +kubebuilder:webhook:path=/mutate-hearthrack-com-v1beta1-hearthjob,mutating=true,failurePolicy=fail,sideEffects=None,groups=hearthrack.com,resources=hearthjobs,verbs=create;update,versions=v1beta1,name=mhearthjob-v1beta1.kb.io,admissionReviewVersions=v1

type HearthJobCustomDefaulter struct{}

func (d *HearthJobCustomDefaulter) Default(_ context.Context, obj *hearthrackv1beta1.HearthJob) error {
	if obj.Spec.Priority == "" {
		obj.Spec.Priority = "medium"
	}
	if obj.Spec.ServiceClass == "" {
		obj.Spec.ServiceClass = "LOW"
	}
	return nil
}

// +kubebuilder:webhook:path=/validate-hearthrack-com-v1beta1-hearthjob,mutating=false,failurePolicy=fail,sideEffects=None,groups=hearthrack.com,resources=hearthjobs,verbs=create;update,versions=v1beta1,name=vhearthjob-v1beta1.kb.io,admissionReviewVersions=v1

type HearthJobCustomValidator struct {
	// Client reads the namespace's opt-in labels. Only used for a job that
	// mounts a PersistentVolumeClaim or reads a Secret.
	Client client.Reader
}

func (v *HearthJobCustomValidator) ValidateCreate(ctx context.Context, obj *hearthrackv1beta1.HearthJob) (admission.Warnings, error) {
	if err := v.validateOptIns(ctx, obj); err != nil {
		return nil, err
	}
	return validateHearthJob(obj)
}

// ValidateUpdate checks the opt-ins only when spec.container changes: the
// controller's own finalizer updates, and any metadata edit, must still pass
// for a job stored before its namespace was opted in, or it could never be
// deleted.
func (v *HearthJobCustomValidator) ValidateUpdate(ctx context.Context, oldObj, newObj *hearthrackv1beta1.HearthJob) (admission.Warnings, error) {
	if !equality.Semantic.DeepEqual(oldObj.Spec.Container, newObj.Spec.Container) {
		if err := v.validateOptIns(ctx, newObj); err != nil {
			return nil, err
		}
	}
	return validateHearthJob(newObj)
}

// validateOptIns refuses early a job that mounts a PersistentVolumeClaim or
// reads a Secret in a namespace not opted in for it. The controller enforces
// the same rules on every object; this only spares the caller a job that
// would wait forever.
func (v *HearthJobCustomValidator) validateOptIns(ctx context.Context, job *hearthrackv1beta1.HearthJob) error {
	claims, secrets := job.Spec.Container.MountsClaim(), job.Spec.Container.ReadsSecret()
	if !claims && !secrets {
		return nil
	}
	var ns corev1.Namespace
	if err := v.Client.Get(ctx, client.ObjectKey{Name: job.Namespace}, &ns); err != nil {
		return fmt.Errorf("reading namespace %q for the job opt-ins: %w", job.Namespace, err)
	}
	if claims && !hearthrackv1beta1.NamespaceAllowsClaims(ns.Labels) {
		return fmt.Errorf("spec.container.volumes mounts a PersistentVolumeClaim, and namespace %q is not opted in: a cluster administrator must label it %s=%s",
			job.Namespace, hearthrackv1beta1.JobVolumesNamespaceLabel, hearthrackv1beta1.JobVolumesAllowed)
	}
	if secrets && !hearthrackv1beta1.NamespaceAllowsSecrets(ns.Labels) {
		return fmt.Errorf("spec.container reads a Secret (env secretKeyRef or envFrom secretRef), and namespace %q is not opted in: a cluster administrator must label it %s=%s",
			job.Namespace, hearthrackv1beta1.JobSecretsNamespaceLabel, hearthrackv1beta1.JobSecretsAllowed)
	}
	return nil
}

func (v *HearthJobCustomValidator) ValidateDelete(_ context.Context, _ *hearthrackv1beta1.HearthJob) (admission.Warnings, error) {
	return nil, nil
}

// validateHearthJob warns when the pipeline is not one Hearthrack knows about. It
// deliberately does not hard-reject: `pipeline` names an Argo
// WorkflowTemplate that lives in the cluster and that Hearthrack does not own, so
// enumerating other people's templates is not Hearthrack's business (F9).
//
// The GPU/serviceClass:LOW rule that used to live here is gone (F8). It
// coupled two orthogonal properties — how much hardware a job wants, and how
// preemptible it is — and rested on a hardware fact with an expiry date (one
// Pascal P4). It was also only ever reachable for the three pipelines in
// knownPipelines, so it constrained nothing anyone had hit. Scheduling
// priority is SchedulingPolicy's and the hearthrack-* PriorityClasses' job.
//
// Guarded on job.Spec.Pipeline != "" since stage 1 (typed job submission):
// pipeline and container are now mutually exclusive (CEL-enforced), so a
// container-only job has pipeline == "" and, before this guard, hit this
// same unknown-pipeline warning on every single create/update — a spurious
// admission warning on 100% of container jobs from day one of that field
// being usable. That trains callers to ignore this webhook's warnings
// altogether, including the pipeline jobs where the warning is real and
// meant to be read. See hearthrack-stage1-report.md concern #2.
func validateHearthJob(job *hearthrackv1beta1.HearthJob) (admission.Warnings, error) {
	if job.Spec.Pipeline == "" {
		return nil, nil
	}
	if !knownPipelines[job.Spec.Pipeline] {
		known := make([]string, 0, len(knownPipelines))
		for k := range knownPipelines {
			known = append(known, k)
		}
		sort.Strings(known)
		return admission.Warnings{fmt.Sprintf("pipeline %q not in known list %v; ensure WorkflowTemplate exists", job.Spec.Pipeline, known)}, nil
	}
	return nil, nil
}
