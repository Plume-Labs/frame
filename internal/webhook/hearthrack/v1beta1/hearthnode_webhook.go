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
	"net"

	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// nolint:unused
var hearthnodelog = logf.Log.WithName("hearthnode-resource")

// SetupHearthNodeWebhookWithManager registers the webhook for HearthNode in the manager.
func SetupHearthNodeWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &hearthrackv1beta1.HearthNode{}).
		WithValidator(&HearthNodeCustomValidator{}).
		WithDefaulter(&HearthNodeCustomDefaulter{}).
		Complete()
}

// +kubebuilder:webhook:path=/mutate-hearthrack-com-v1beta1-hearthnode,mutating=true,failurePolicy=fail,sideEffects=None,groups=hearthrack.com,resources=hearthnodes,verbs=create;update,versions=v1beta1,name=mhearthnode-v1beta1.kb.io,admissionReviewVersions=v1

type HearthNodeCustomDefaulter struct{}

func (d *HearthNodeCustomDefaulter) Default(_ context.Context, obj *hearthrackv1beta1.HearthNode) error {
	if obj.Spec.Hostname == "" {
		obj.Spec.Hostname = obj.Name
	}
	return nil
}

// +kubebuilder:webhook:path=/validate-hearthrack-com-v1beta1-hearthnode,mutating=false,failurePolicy=fail,sideEffects=None,groups=hearthrack.com,resources=hearthnodes,verbs=create;update,versions=v1beta1,name=vhearthnode-v1beta1.kb.io,admissionReviewVersions=v1

type HearthNodeCustomValidator struct{}

func (v *HearthNodeCustomValidator) ValidateCreate(_ context.Context, obj *hearthrackv1beta1.HearthNode) (admission.Warnings, error) {
	return validateHearthNode(obj)
}

func (v *HearthNodeCustomValidator) ValidateUpdate(_ context.Context, _, newObj *hearthrackv1beta1.HearthNode) (admission.Warnings, error) {
	return validateHearthNode(newObj)
}

func (v *HearthNodeCustomValidator) ValidateDelete(_ context.Context, _ *hearthrackv1beta1.HearthNode) (admission.Warnings, error) {
	return nil, nil
}

func validateHearthNode(fn *hearthrackv1beta1.HearthNode) (admission.Warnings, error) {
	if net.ParseIP(fn.Spec.IP) == nil {
		return nil, fmt.Errorf("spec.ip %q is not a valid IP address", fn.Spec.IP)
	}

	// Whatever network detail is present must be well-formed. None of it is
	// required: HearthNode classifies a node and no longer provisions one (the
	// Talos path, and spec.disk that gated it, are gone), so the network block
	// is descriptive.
	for _, dns := range fn.Spec.Network.DNS {
		if net.ParseIP(dns) == nil {
			return nil, fmt.Errorf("spec.network.dns entry %q is not a valid IP address", dns)
		}
	}
	return nil, nil
}
