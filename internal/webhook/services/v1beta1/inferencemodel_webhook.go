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
	"slices"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider/inference"
)

// SetupInferenceModelWebhookWithManager registers the webhook for InferenceModel.
func SetupInferenceModelWebhookWithManager(mgr ctrl.Manager, p *inference.Provider) error {
	return ctrl.NewWebhookManagedBy(mgr, &servicesv1beta1.InferenceModel{}).
		WithValidator(&InferenceModelCustomValidator{Reader: mgr.GetClient(), Provider: p}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-services-hearthrack-com-v1beta1-inferencemodel,mutating=false,failurePolicy=fail,sideEffects=None,groups=services.hearthrack.com,resources=inferencemodels,verbs=create;update;delete,versions=v1beta1,name=vinferencemodel-v1beta1.kb.io,admissionReviewVersions=v1

// InferenceModelCustomValidator refuses to delete a model something serves: the
// instance would keep running and report SizeRefused until someone puts the
// model back. It also holds extraArgs to the flags the provider admits. Everything
// else is the CRD's schema, and the configuration's matchConditions skip a model
// without extraArgs, which is what lets the manager seed the catalog before it
// serves this webhook. A dry run is sized too, so that the console can say whether a
// model fits before anyone adds it: the catalog itself may hold one that does not.
type InferenceModelCustomValidator struct {
	Reader   client.Reader
	Provider *inference.Provider
}

// ValidateCreate checks extraArgs.
func (v *InferenceModelCustomValidator) ValidateCreate(
	ctx context.Context, model *servicesv1beta1.InferenceModel,
) (admission.Warnings, error) {
	if err := inference.ValidateModel(model.Spec); err != nil || !isDryRun(ctx) {
		return nil, err
	}
	sizing, err := v.Provider.SizeModel(ctx, model)
	if err != nil {
		// Not a refusal: adding it for good would not be one.
		return admission.Warnings{inference.DoesNotFit + err.Error()}, nil
	}
	return admission.Warnings{v.Provider.Estimate(sizing)}, nil
}

// ValidateUpdate checks extraArgs.
func (v *InferenceModelCustomValidator) ValidateUpdate(
	_ context.Context, _, model *servicesv1beta1.InferenceModel,
) (admission.Warnings, error) {
	return nil, inference.ValidateModel(model.Spec)
}

// ValidateDelete lists what would lose its model.
func (v *InferenceModelCustomValidator) ValidateDelete(
	ctx context.Context, model *servicesv1beta1.InferenceModel,
) (admission.Warnings, error) {
	var services servicesv1beta1.HearthServiceList
	if err := v.Reader.List(ctx, &services); err != nil {
		return nil, fmt.Errorf("listing the HearthServices that may serve %s: %w", model.Name, err)
	}
	var users []string
	for i := range services.Items {
		s := &services.Items[i]
		if s.Spec.Type == "inference" && string(s.Spec.Parameters["model"]) == model.Name {
			users = append(users, s.Namespace+"/"+s.Name)
		}
	}
	if len(users) > 0 {
		slices.Sort(users)
		return nil, fmt.Errorf("inference model %s is served by %s", model.Name, strings.Join(users, ", "))
	}
	return nil, nil
}
