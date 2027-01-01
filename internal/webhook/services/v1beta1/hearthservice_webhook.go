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
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// inferenceAPIKeySecretSuffix mirrors the unexported apiKeySecretSuffix
// constant in internal/services/provider/inference/inference.go, which names
// the Secret that provider owns for its generated API key
// (<HearthService name>-inference-key). Duplicated here, rather than
// exported and imported, because this webhook is deliberately
// provider-agnostic everywhere else — it dispatches through the registry by
// spec.type and never imports a concrete provider package. This one check is
// the sole exception: see the comment on apiKeySecretSuffix in inference.go
// for why the collision is reachable and why it produces a confusing
// BindingConflict message if left to happen at reconcile time instead of
// being refused here.
const inferenceAPIKeySecretSuffix = "-inference-key"

// objectsType is the type of the objects provider.
const objectsType = "objects"

// inferenceType is the type of the inference provider.
const inferenceType = "inference"

// cacheAuthSecretSuffix mirrors authSecretSuffix in
// internal/services/provider/cache/cache.go, for the same reason.
const cacheAuthSecretSuffix = "-valkey-auth"

// nolint:unused
// log is for logging in this package.
var hearthservicelog = logf.Log.WithName("hearthservice-resource")

// SetupHearthServiceWebhookWithManager registers the webhook for HearthService in the manager.
func SetupHearthServiceWebhookWithManager(mgr ctrl.Manager, registry *provider.Registry) error {
	return ctrl.NewWebhookManagedBy(mgr, &servicesv1beta1.HearthService{}).
		WithValidator(&HearthServiceCustomValidator{Registry: registry, Authorize: mayServeModels(mgr.GetClient())}).
		Complete()
}

// TODO(user): change verbs to "verbs=create;update;delete" if you want to enable deletion validation.
// NOTE: If you want to customise the 'path', use the flags '--defaulting-path' or '--validation-path'.
// +kubebuilder:rbac:groups=authorization.k8s.io,resources=subjectaccessreviews,verbs=create
// +kubebuilder:webhook:path=/validate-services-hearthrack-com-v1beta1-hearthservice,mutating=false,failurePolicy=fail,sideEffects=None,groups=services.hearthrack.com,resources=hearthservices,verbs=create;update,versions=v1beta1,name=vhearthservice-v1beta1.kb.io,admissionReviewVersions=v1

// HearthServiceCustomValidator enforces what the CRD cannot.
//
// spec.parameters is a free-form map by design, so the apiserver's own schema
// cannot check it. Rather than let every mistake surface ten seconds later as a
// degraded status, this validator dispatches on spec.type to the schema the
// provider registers, and runs the provider's Size so an instance that will
// never fit is refused by kubectl rather than admitted and left Pending.
type HearthServiceCustomValidator struct {
	Registry *provider.Registry
	// Authorize says whether the requester may change what an inference instance
	// runs.
	Authorize func(ctx context.Context) error
}

// mayServeModels asks for the right to write the catalog. Operators write HearthServices
// for databases and caches, but an inference instance picks the weights, and the
// arguments beside them, that the manager runs on the GPU: the same power as the
// catalog's, which is the administrators'. RBAC decides rather than a group, so a
// GitOps controller passes too.
func mayServeModels(c client.Client) func(context.Context) error {
	return func(ctx context.Context) error {
		req, err := admission.RequestFromContext(ctx)
		if err != nil {
			return err
		}
		extra := make(map[string]authorizationv1.ExtraValue, len(req.UserInfo.Extra))
		for k, v := range req.UserInfo.Extra {
			extra[k] = authorizationv1.ExtraValue(v)
		}
		review := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
			User: req.UserInfo.Username, UID: req.UserInfo.UID, Groups: req.UserInfo.Groups, Extra: extra,
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Group: servicesv1beta1.GroupVersion.Group, Resource: "inferencemodels", Verb: "update",
			},
		}}
		if err := c.Create(ctx, review); err != nil {
			return fmt.Errorf("checking who may change an inference service: %w", err)
		}
		if !review.Status.Allowed {
			return fmt.Errorf("only whoever may update inferencemodels, the administrators, may change an inference service")
		}
		return nil
	}
}

func (v *HearthServiceCustomValidator) ValidateCreate(
	ctx context.Context, svc *servicesv1beta1.HearthService,
) (admission.Warnings, error) {
	if svc.Spec.Type == inferenceType {
		if err := v.Authorize(ctx); err != nil {
			return nil, err
		}
	}
	return v.validate(ctx, svc, true)
}

func (v *HearthServiceCustomValidator) ValidateUpdate(
	ctx context.Context, oldObj, newObj *servicesv1beta1.HearthService,
) (admission.Warnings, error) {
	// The provisioned workload belongs to the provider that made it. Switching
	// type would orphan it: the new provider does not recognise it, and the old
	// one is no longer consulted.
	if oldObj.Spec.Type != "" && oldObj.Spec.Type != newObj.Spec.Type {
		return nil, fmt.Errorf(
			"spec.type is immutable: it is %q and cannot become %q. Delete the service and create a new one",
			oldObj.Spec.Type, newObj.Spec.Type)
	}
	// The controller's own writes pass here. Sizing reads a catalog that can move
	// under an instance: refusing it would keep a finalizer on, or a label off, an
	// object nobody is resizing.
	if newObj.DeletionTimestamp != nil {
		return nil, nil
	}
	// An objects claim is found, and its binding published, by these names: once the
	// service has served, moving one would look for another claim, or leave the old Secret behind.
	if newObj.Spec.Type == objectsType && oldObj.Status.Binding.Endpoint != "" {
		for _, k := range []string{"claimName", "binding"} {
			if oldObj.Spec.Parameters[k] != newObj.Spec.Parameters[k] {
				return nil, fmt.Errorf("parameters.%s is immutable on an %s service that has served: it is %q and cannot become %q. "+
					"Delete the service and create a new one", k, objectsType, oldObj.Spec.Parameters[k], newObj.Spec.Parameters[k])
			}
		}
	}
	if newObj.Spec.Type == inferenceType && !equality.Semantic.DeepEqual(oldObj.Spec, newObj.Spec) {
		if err := v.Authorize(ctx); err != nil {
			return nil, err
		}
	}
	return v.validate(ctx, newObj, !maps.Equal(oldObj.Spec.Parameters, newObj.Spec.Parameters) ||
		oldObj.Spec.ServiceClass != newObj.Spec.ServiceClass)
}

func (v *HearthServiceCustomValidator) ValidateDelete(
	_ context.Context, _ *servicesv1beta1.HearthService,
) (admission.Warnings, error) {
	return nil, nil
}

// estimator is a provider that words a sizing for whoever asks before applying.
type estimator interface {
	Estimate(provider.Sizing) string
}

// admitter is a provider that has more to check than an instance's size.
type admitter interface {
	Admit(context.Context, *servicesv1beta1.HearthService, provider.Sizing) error
}

func isDryRun(ctx context.Context) bool {
	req, err := admission.RequestFromContext(ctx)
	return err == nil && req.DryRun != nil && *req.DryRun
}

func (v *HearthServiceCustomValidator) validate(
	ctx context.Context, svc *servicesv1beta1.HearthService, size bool,
) (admission.Warnings, error) {
	var warnings admission.Warnings
	p, err := v.Registry.Get(svc.Spec.Type)
	if err != nil {
		return nil, fmt.Errorf("spec.type: %w", err)
	}

	params := provider.Params(svc.Spec.Parameters)
	if err := validateAgainstSchema(p.ParameterSchema(), params); err != nil {
		return nil, fmt.Errorf("spec.parameters: %w", err)
	}

	if size {
		sizing, err := p.Size(params)
		if err != nil {
			return nil, fmt.Errorf("spec.parameters: %w", err)
		}
		if a, ok := p.(admitter); ok {
			if err := a.Admit(ctx, svc, sizing); err != nil {
				return nil, err
			}
		}
		if e, ok := p.(estimator); ok && isDryRun(ctx) {
			warnings = append(warnings, e.Estimate(sizing))
		}
	}

	if slices.Contains(svc.Spec.Binding.ProjectTo, "") {
		return nil, fmt.Errorf("spec.binding.projectTo contains an empty namespace")
	}

	if name := svc.Spec.Binding.SecretName; name != "" {
		// A Secret name must be a valid DNS-1123 subdomain — the same rule
		// Kubernetes applies to the object itself. Left unvalidated, a name
		// like "My_Secret" is admitted, and every write the controller then
		// attempts against it fails identically on every reconcile: the
		// instance error-loops with backoff while status keeps reporting the
		// last-known-good phase and secretRef forever, actively lying rather
		// than merely stalling. checkNamespaceExists in binding.go rejects
		// spec.binding.projectTo entries the analogous way, with
		// IsDNS1123Label; this is the same idea one level up, at admission.
		if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
			return nil, fmt.Errorf("spec.binding.secretName %q is not a valid Secret name: %s",
				name, strings.Join(errs, "; "))
		}

		// This exact coordinate collides with the inference provider's own
		// API-key Secret (see inferenceAPIKeySecretSuffix). Left unchecked,
		// claimNewCoordinates in binding.go finds that Secret already sitting
		// there, unrecorded in status.binding.projected, and permanently
		// degrades the instance with BindingConflict — a message that claims
		// the Secret "was not written by" this HearthService, when it was,
		// just by a different Secret this same HearthService owns. Refusing
		// it here, with its own reason, replaces that confusing message with
		// one that names the actual cause.
		if svc.Spec.Type == "inference" && name == svc.Name+inferenceAPIKeySecretSuffix {
			return nil, fmt.Errorf(
				"spec.binding.secretName %q collides with the inference provider's own API-key Secret "+
					"for this HearthService; choose a different name",
				name)
		}
		if svc.Spec.Type == "cache" && name == svc.Name+cacheAuthSecretSuffix {
			return nil, fmt.Errorf(
				"spec.binding.secretName %q collides with the cache provider's own auth Secret "+
					"for this HearthService; choose a different name",
				name)
		}
	}

	return warnings, nil
}

// validateAgainstSchema checks a parameter map against a provider's schema.
//
// Parameters are map[string]string, so the schema's job here is presence,
// allowed values and shape — not types. Running the full JSON Schema validator
// would mean converting the map to unstructured JSON on every admission for
// checks this covers directly.
func validateAgainstSchema(schema *provider.Schema, params map[string]string) error {
	for _, required := range schema.Required {
		if params[required] == "" {
			return fmt.Errorf("%s is required", required)
		}
	}

	for key, value := range params {
		prop, known := schema.Properties[key]
		if !known {
			return fmt.Errorf("%s is not a parameter this type accepts", key)
		}
		if len(prop.Enum) > 0 && !enumAllows(prop.Enum, value) {
			return fmt.Errorf("%s: %q is not one of the accepted values", key, value)
		}
		if prop.Pattern != "" {
			ok, err := regexp.MatchString(prop.Pattern, value)
			if err != nil || !ok {
				return fmt.Errorf("%s: %q does not match %s", key, value, prop.Pattern)
			}
		}
	}
	return nil
}

func enumAllows(enum []apiextensionsv1.JSON, value string) bool {
	quoted := strconv.Quote(value)
	for _, allowed := range enum {
		if string(allowed.Raw) == quoted {
			return true
		}
	}
	return false
}
