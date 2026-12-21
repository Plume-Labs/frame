// Package objects provides FrameService type "objects": one S3 bucket, asked
// for through a Rook ObjectBucketClaim on the ceph-bucket StorageClass. The
// object store itself stays outside Frame.
//
// The rules are the postgres provider's, for the same reason: the claim holds
// data, since its storage class deletes the bucket with it.
//
//   - The claim is data: no owner reference, never in status.provisioned, no
//     delete verb for the manager, and helm.sh/resource-policy=keep.
//   - A claim that exists is taken only by adoptUID, its real UID, compared on
//     every pass. Adoption writes metadata (label, annotations) and never the
//     spec, which is immutable and belongs to whoever rendered it.
//   - A claim is created only with create="true", for a FrameService that never
//     served. One that served and lost its claim degrades; a new claim would
//     be an empty bucket under the same name.
package objects

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	servicesv1beta1 "github.com/Plume-Labs/frame/api/services/v1beta1"
	"github.com/Plume-Labs/frame/internal/services/provider"
	"github.com/Plume-Labs/frame/internal/services/provider/bucketclaim"
)

// ClaimedUIDAnnotation is the UID the claim was made on: a claim restored from
// a backup brings the label back under a new UID.
const ClaimedUIDAnnotation = "services.plume-labs.io/claimed-uid"

// Reasons, all of which wait for a person except Pending and Bound.
const (
	ReasonNameClash       = "BindingNameClash"
	ReasonOperatorMissing = "OperatorMissing"
	ReasonAdoptionMissing = "AdoptionTargetMissing"
	ReasonClaimMissing    = "ClaimMissing"
	ReasonInstanceLost    = "InstanceLost"
	ReasonNotOwned        = "ClaimNotOwned"
	ReasonSpecDrift       = "SpecDrift"
	ReasonProvisioning    = "Provisioning"
	ReasonNotBound        = "ClaimNotBound"
	ReasonBound           = "Bound"
)

// Provider implements provider.Provisioner.
type Provider struct{ client client.Client }

// New builds the provider.
func New(c client.Client) *Provider { return &Provider{client: c} }

// Type is the spec.type value.
func (p *Provider) Type() string { return "objects" }

// ParameterSchema is what the webhook enforces.
func (p *Provider) ParameterSchema() *provider.Schema {
	return &apiextensionsv1.JSONSchemaProps{
		Type: "object",
		Properties: map[string]apiextensionsv1.JSONSchemaProps{
			"adoptUID": {
				Type:        "string",
				Description: "UID of an existing claim to take over, compared on every pass. Excludes create.",
				Pattern:     `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`,
			},
			"create": {
				Type:        "string",
				Description: "true creates the claim if this FrameService never served. Without it, nothing is ever created.",
				Enum:        []apiextensionsv1.JSON{{Raw: []byte(`"true"`)}},
			},
			"claimName": {
				Type: "string",
				Description: "Name of the ObjectBucketClaim, and of its ConfigMap and Secret. Defaults to the FrameService name, " +
					"which the binding Secret also defaults to: name the existing claim here, or move spec.binding.secretName.",
				Pattern: `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`,
			},
			"bucketName": {
				Type:        "string",
				Description: "generateBucketName of a claim being created: the prefix of the bucket's name. Defaults to the FrameService name. Ignored on adoption.",
				Pattern:     `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`,
			},
			"binding": {
				Type: "string",
				Description: "none publishes no credentials Secret, for consumers reading the claim's own: " +
					"the manager then needs no read on Secrets in the namespace.",
				Enum: []apiextensionsv1.JSON{{Raw: []byte(`"none"`)}},
			},
		},
	}
}

// Size checks what the schema's patterns cannot. A bucket has no footprint here.
func (p *Provider) Size(params map[string]string) (provider.Sizing, error) {
	if params["adoptUID"] != "" && params["create"] != "" {
		return provider.Sizing{}, errors.New("adoptUID and create exclude each other")
	}
	return provider.Sizing{}, nil
}

func degraded(reason, format string, args ...any) provider.Result {
	return provider.Result{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// Reconcile converges the claim, or says why it will not.
func (p *Provider) Reconcile(ctx context.Context, svc *servicesv1beta1.FrameService) (provider.Result, error) {
	params := provider.Params(svc.Spec.Parameters)
	adoptUID, create := params["adoptUID"], params["create"] == "true"

	name := claimName(svc)
	if params["binding"] != "none" {
		secret := cmp.Or(svc.Spec.Binding.SecretName, svc.Name)
		if name == secret {
			return degraded(ReasonNameClash,
				"nothing written: the claim %s and the binding Secret the controller writes share a name, and the controller would overwrite the claim's Secret: "+
					"set claimName to the existing claim's name and/or spec.binding.secretName to another name", name), nil
		}
	}
	obc := bucketclaim.New(svc, name)
	err := p.client.Get(ctx, client.ObjectKeyFromObject(obc), obc)
	switch {
	case meta.IsNoMatchError(err):
		return degraded(ReasonOperatorMissing, "the ObjectBucketClaim CRD is not installed"), nil
	case apierrors.IsNotFound(err):
		return p.reconcileAbsent(ctx, svc, name, adoptUID, create, params["bucketName"])
	case err != nil:
		return provider.Result{}, fmt.Errorf("reading the bucket claim: %w", err)
	}

	if other := obc.GetLabels()[bucketclaim.OwnerLabel]; other != "" && other != svc.Name {
		return degraded(ReasonNotOwned, "the bucket claim %s belongs to FrameService %s: not taken", name, other), nil
	}
	claimed := obc.GetLabels()[bucketclaim.OwnerLabel] == svc.Name && obc.GetAnnotations()[ClaimedUIDAnnotation] == string(obc.GetUID())
	if adoptUID != string(obc.GetUID()) && (adoptUID != "" || !create || !claimed) {
		return degraded(ReasonNotOwned,
			"a bucket claim %s exists (UID %s) and this FrameService does not claim it: set adoptUID to take it over",
			obc.GetName(), obc.GetUID()), nil
	}
	if class, _, _ := unstructured.NestedString(obc.Object, "spec", "storageClassName"); class != bucketclaim.Class {
		return degraded(ReasonSpecDrift, "nothing written: the claim's storageClassName is %q, not %q", class, bucketclaim.Class), nil
	}
	if !claimed || obc.GetAnnotations()[bucketclaim.KeepAnnotation] != bucketclaim.KeepValue {
		if err := p.claim(ctx, obc, svc); err != nil {
			return provider.Result{}, err
		}
	}
	if phase, _, _ := unstructured.NestedString(obc.Object, "status", "phase"); phase != "Bound" {
		return degraded(ReasonNotBound, "the bucket claim %s is %q, not Bound yet", obc.GetName(), phase), nil
	}
	return provider.Result{Ready: true, Reason: ReasonBound, Message: fmt.Sprintf("bucket claim %s bound", obc.GetName())}, nil
}

func (p *Provider) reconcileAbsent(ctx context.Context, svc *servicesv1beta1.FrameService, name, adoptUID string, create bool, prefix string) (provider.Result, error) {
	switch {
	case adoptUID != "":
		return degraded(ReasonAdoptionMissing, "bucket claim %s (UID %s) does not exist: nothing created", name, adoptUID), nil
	case !create:
		return degraded(ReasonClaimMissing, "bucket claim %s does not exist, and create is not set: nothing created", name), nil
	case svc.Status.Binding.Endpoint != "":
		return degraded(ReasonInstanceLost,
			"bucket claim %s was serving and has disappeared: not recreated, a new bucket would be empty; restore it", name), nil
	}
	if prefix == "" {
		prefix = svc.Name
	}
	created, err := bucketclaim.Ensure(ctx, p.client, svc, name, prefix)
	if err != nil {
		return provider.Result{}, fmt.Errorf("creating the bucket claim: %w", err)
	}
	if !created {
		// Someone made it between the read and now: it is not ours to claim.
		return degraded(ReasonNotOwned, "a bucket claim %s appeared meanwhile: not taken; set adoptUID to take it over", name), nil
	}
	obc := bucketclaim.New(svc, name)
	if err := p.client.Get(ctx, client.ObjectKeyFromObject(obc), obc); err != nil {
		return provider.Result{}, fmt.Errorf("reading the bucket claim: %w", err)
	}
	if err := p.claim(ctx, obc, svc); err != nil {
		return provider.Result{}, err
	}
	return degraded(ReasonProvisioning, "bucket claim %s created, waiting for it to bind", name), nil
}

// claim marks the claim as this FrameService's. Metadata only: the spec is
// immutable and not ours.
func (p *Provider) claim(ctx context.Context, obc *unstructured.Unstructured, svc *servicesv1beta1.FrameService) error {
	err := bucketclaim.Merge(ctx, p.client, obc, map[string]any{"metadata": map[string]any{
		"labels": map[string]any{bucketclaim.OwnerLabel: svc.Name},
		"annotations": map[string]any{
			bucketclaim.KeepAnnotation: bucketclaim.KeepValue,
			ClaimedUIDAnnotation:       string(obc.GetUID()),
		},
	}})
	if err != nil {
		return fmt.Errorf("claiming the bucket claim: %w", err)
	}
	return nil
}

// claimName is the claim's name, and its ConfigMap's and Secret's.
func claimName(svc *servicesv1beta1.FrameService) string {
	return cmp.Or(provider.Params(svc.Spec.Parameters)["claimName"], svc.Name)
}

// Bind publishes the keys an ObjectBucketClaim gives its consumers, so a
// consumer's own mapping keeps working, plus endpoint: the internal URL. It
// refuses, publishing nothing, when a key a consumer needs is missing.
func (p *Provider) Bind(ctx context.Context, svc *servicesv1beta1.FrameService) (provider.Binding, error) {
	var cm corev1.ConfigMap
	key := client.ObjectKey{Namespace: svc.Namespace, Name: claimName(svc)}
	if err := p.client.Get(ctx, key, &cm); err != nil {
		return provider.Binding{}, fmt.Errorf("reading the bucket claim's ConfigMap: %w", err)
	}
	host, port, bucket := cm.Data["BUCKET_HOST"], cm.Data["BUCKET_PORT"], cm.Data["BUCKET_NAME"]
	if host == "" || bucket == "" {
		return provider.Binding{}, fmt.Errorf("ConfigMap %s lacks BUCKET_HOST or BUCKET_NAME", key.Name)
	}
	hostPort := host
	if port != "" {
		hostPort = host + ":" + port
	}
	if provider.Params(svc.Spec.Parameters)["binding"] == "none" {
		return provider.Binding{Endpoint: hostPort, None: true}, nil
	}
	var secret corev1.Secret
	if err := p.client.Get(ctx, key, &secret); err != nil {
		if apierrors.IsForbidden(err) {
			return provider.Binding{}, &provider.SecretAccessForbidden{Namespace: svc.Namespace, Action: "read"}
		}
		return provider.Binding{}, fmt.Errorf("reading the bucket claim's Secret: %w", err)
	}
	if len(secret.Data["AWS_ACCESS_KEY_ID"]) == 0 || len(secret.Data["AWS_SECRET_ACCESS_KEY"]) == 0 {
		return provider.Binding{}, fmt.Errorf("the Secret %s lacks AWS_ACCESS_KEY_ID or AWS_SECRET_ACCESS_KEY", key.Name)
	}
	scheme := "http"
	if port == "443" {
		scheme = "https"
	}
	data := map[string][]byte{
		"BUCKET_HOST":           []byte(host),
		"BUCKET_NAME":           []byte(bucket),
		"AWS_ACCESS_KEY_ID":     secret.Data["AWS_ACCESS_KEY_ID"],
		"AWS_SECRET_ACCESS_KEY": secret.Data["AWS_SECRET_ACCESS_KEY"],
		"endpoint":              []byte(scheme + "://" + hostPort),
	}
	if port != "" {
		data["BUCKET_PORT"] = []byte(port)
	}
	if region := cm.Data["BUCKET_REGION"]; region != "" {
		data["BUCKET_REGION"] = []byte(region)
	}
	return provider.Binding{Endpoint: hostPort, Data: data}, nil
}

var _ provider.Provisioner = (*Provider)(nil)
