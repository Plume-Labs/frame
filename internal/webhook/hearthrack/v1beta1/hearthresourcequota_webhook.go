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

	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// nolint:unused
var hearthresourcequotalog = logf.Log.WithName("hearthresourcequota-resource")

// SetupHearthResourceQuotaWebhookWithManager registers the webhook for HearthResourceQuota in the manager.
func SetupHearthResourceQuotaWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &hearthrackv1beta1.HearthResourceQuota{}).
		WithValidator(&HearthResourceQuotaCustomValidator{}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-hearthrack-com-v1beta1-hearthresourcequota,mutating=false,failurePolicy=fail,sideEffects=None,groups=hearthrack.com,resources=hearthresourcequotas,verbs=create;update,versions=v1beta1,name=vhearthresourcequota-v1beta1.kb.io,admissionReviewVersions=v1

type HearthResourceQuotaCustomValidator struct{}

func (v *HearthResourceQuotaCustomValidator) ValidateCreate(_ context.Context, obj *hearthrackv1beta1.HearthResourceQuota) (admission.Warnings, error) {
	return validateHearthResourceQuota(obj)
}

func (v *HearthResourceQuotaCustomValidator) ValidateUpdate(_ context.Context, _, newObj *hearthrackv1beta1.HearthResourceQuota) (admission.Warnings, error) {
	return validateHearthResourceQuota(newObj)
}

func (v *HearthResourceQuotaCustomValidator) ValidateDelete(_ context.Context, _ *hearthrackv1beta1.HearthResourceQuota) (admission.Warnings, error) {
	return nil, nil
}

func validateHearthResourceQuota(frq *hearthrackv1beta1.HearthResourceQuota) (admission.Warnings, error) {
	if frq.Spec.MaxGPUs == 0 && frq.Spec.MaxCPU == nil && frq.Spec.MaxMemory == nil && frq.Spec.MaxJobs == 0 {
		return nil, fmt.Errorf("at least one limit (maxGPUs, maxCPU, maxMemory, maxJobs) must be set")
	}
	return nil, nil
}
