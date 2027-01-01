// Package objects provides HearthService type "objects": one S3 bucket, asked
// for through a Rook ObjectBucketClaim on the ceph-bucket StorageClass. The
// object store itself stays outside Hearthrack.
//
// The rules are the postgres provider's, for the same reason: the claim holds
// data, since its storage class deletes the bucket with it.
//
//   - The claim is data: no owner reference, never in status.provisioned, no
//     delete verb for the manager, and helm.sh/resource-policy=keep.
//   - A claim that exists is taken only by adoptUID, its real UID, compared on
//     every pass. Adoption writes metadata (label, annotations) and never the
//     spec, which is immutable and belongs to whoever rendered it.
//   - A claim is created only with create="true", for a HearthService that never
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

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
	"github.com/hearthrack/hearthrack/internal/services/provider/bucketclaim"
)

// ClaimedUIDAnnotation is the UID the claim was made on: a claim restored from
// a backup brings the label back under a new UID.
const bindingNone = "none"

const ClaimedUIDAnnotation = "services.hearthrack.com/claimed-uid"

// Reasons, all of which wait for a person except Pending and Bound.
const (
	ReasonNameClash       = "BindingNameClash"
	ReasonNameTaken       = "ClaimNameTaken"
	ReasonDataIncomplete  = "ClaimDataIncomplete"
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
				Description: "true creates the claim if this HearthService never served. Without it, nothing is ever created.",
				Enum:        []apiextensionsv1.JSON{{Raw: []byte(`"true"`)}},
			},
			"claimName": {
				Type: "string",
				Description: "Name of the ObjectBucketClaim, and of its ConfigMap and Secret. Defaults to the HearthService name, " +
					"which the binding Secret also defaults to: name the existing claim here, or move spec.binding.secretName.",
				Pattern: `^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`, // at most 63: the schema subset has no MaxLength
			},
			"bucketName": {
				Type:        "string",
				Description: "generateBucketName of a claim being created: the prefix of the bucket's name. Defaults to the HearthService name. Ignored on adoption.",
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
func (p *Provider) Reconcile(ctx context.Context, svc *servicesv1beta1.HearthService) (provider.Result, error) {
	params := provider.Params(svc.Spec.Parameters)
	adoptUID, create := params["adoptUID"], params["create"] == "true"

	name := claimName(svc)
	if params["binding"] != bindingNone {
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
		return p.reconcileAbsent(ctx, svc, name, adoptUID, create, params["bucketName"], params["binding"] == bindingNone)
	case err != nil:
		return provider.Result{}, fmt.Errorf("reading the bucket claim: %w", err)
	}

	if other := obc.GetLabels()[bucketclaim.OwnerLabel]; other != "" && other != svc.Name {
		return degraded(ReasonNotOwned, "the bucket claim %s belongs to HearthService %s: not taken", name, other), nil
	}
	claimed := obc.GetLabels()[bucketclaim.OwnerLabel] == svc.Name && obc.GetAnnotations()[ClaimedUIDAnnotation] == string(obc.GetUID())
	if adoptUID != string(obc.GetUID()) && (adoptUID != "" || !create || !claimed) {
		return degraded(ReasonNotOwned,
			"a bucket claim %s exists (UID %s) and this HearthService does not claim it: set adoptUID to take it over",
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
	d, err := p.read(ctx, svc, params["binding"] != bindingNone)
	// A claim seen Bound has served: remember it where the claim's deletion cannot
	// take it. The controller copies svc.Status.Binding into every status write,
	// degraded or not, so this survives a binding that never completes.
	// Without a host yet, the claim's name stands in until Bind publishes the real one.
	if svc.Status.Binding.Endpoint == "" {
		svc.Status.Binding.Endpoint = cmp.Or(d.hostPort(), name)
	}
	var incomplete *incompleteError
	var forbidden *provider.SecretAccessForbidden
	switch {
	case errors.As(err, &incomplete):
		return degraded(ReasonDataIncomplete, "the bucket claim %s is Bound but %s", obc.GetName(), incomplete.what), nil
	case errors.As(err, &forbidden):
		// Bind reports it, with the grant that is missing.
	case err != nil:
		return provider.Result{}, err
	}
	return provider.Result{Ready: true, Reason: ReasonBound, Message: fmt.Sprintf("bucket claim %s bound", obc.GetName())}, nil
}

func (p *Provider) reconcileAbsent(ctx context.Context, svc *servicesv1beta1.HearthService, name, adoptUID string, create bool, prefix string, none bool) (provider.Result, error) {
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
	// Rook names the claim's ConfigMap and Secret after the claim: one already
	// there is somebody else's and would be overwritten.
	// With binding none the manager may hold no Secret grant: the Secret is then
	// neither read nor written, and a refused read is no reason to stop.
	for _, obj := range []client.Object{&corev1.ConfigMap{}, &corev1.Secret{}} {
		if _, isSecret := obj.(*corev1.Secret); isSecret && none {
			continue
		}
		err := p.client.Get(ctx, client.ObjectKey{Namespace: svc.Namespace, Name: name}, obj)
		switch {
		case err == nil:
			return degraded(ReasonNameTaken, "nothing created: a %T named %s already exists in the namespace and is not this claim's; "+
				"set claimName to another name", obj, name), nil
		case apierrors.IsForbidden(err) && none:
		case apierrors.IsForbidden(err):
			return degraded(provider.ReasonSecretAccessForbidden, "%s", (&provider.SecretAccessForbidden{Namespace: svc.Namespace, Action: "read"}).Error()), nil
		case !apierrors.IsNotFound(err):
			return provider.Result{}, fmt.Errorf("checking that the name %s is free: %w", name, err)
		}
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

// claim marks the claim as this HearthService's. Metadata only: the spec is
// immutable and not ours.
func (p *Provider) claim(ctx context.Context, obc *unstructured.Unstructured, svc *servicesv1beta1.HearthService) error {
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

// claimData is what the claim's ConfigMap and Secret hold.
type claimData struct {
	host, port, bucket, region string
	accessKey, secretKey       []byte
}

func (d claimData) hostPort() string {
	if d.port == "" {
		return d.host
	}
	return d.host + ":" + d.port
}

// incompleteError names what is missing; it carries no value.
type incompleteError struct{ what string }

func (e *incompleteError) Error() string { return e.what }

// read gets the claim's data, as far as it goes: a partial answer comes back
// with its error. Both Bind and Reconcile use it, so they cannot disagree on
// what a usable claim is.
func (p *Provider) read(ctx context.Context, svc *servicesv1beta1.HearthService, withSecret bool) (claimData, error) {
	var d claimData
	var cm corev1.ConfigMap
	key := client.ObjectKey{Namespace: svc.Namespace, Name: claimName(svc)}
	if err := p.client.Get(ctx, key, &cm); err != nil {
		if apierrors.IsNotFound(err) {
			return d, &incompleteError{"its ConfigMap does not exist"}
		}
		return d, fmt.Errorf("reading the bucket claim's ConfigMap: %w", err)
	}
	d.host, d.port, d.bucket, d.region = cm.Data["BUCKET_HOST"], cm.Data["BUCKET_PORT"], cm.Data["BUCKET_NAME"], cm.Data["BUCKET_REGION"]
	if d.host == "" || d.bucket == "" {
		return d, &incompleteError{"its ConfigMap lacks BUCKET_HOST or BUCKET_NAME"}
	}
	if !withSecret {
		return d, nil
	}
	var secret corev1.Secret
	if err := p.client.Get(ctx, key, &secret); err != nil {
		switch {
		case apierrors.IsForbidden(err):
			return d, &provider.SecretAccessForbidden{Namespace: svc.Namespace, Action: "read"}
		case apierrors.IsNotFound(err):
			return d, &incompleteError{"its Secret does not exist"}
		}
		return d, fmt.Errorf("reading the bucket claim's Secret: %w", err)
	}
	d.accessKey, d.secretKey = secret.Data["AWS_ACCESS_KEY_ID"], secret.Data["AWS_SECRET_ACCESS_KEY"]
	if len(d.accessKey) == 0 || len(d.secretKey) == 0 {
		return d, &incompleteError{"its Secret lacks AWS_ACCESS_KEY_ID or AWS_SECRET_ACCESS_KEY"}
	}
	return d, nil
}

// claimName is the claim's name, and its ConfigMap's and Secret's.
func claimName(svc *servicesv1beta1.HearthService) string {
	return cmp.Or(provider.Params(svc.Spec.Parameters)["claimName"], svc.Name)
}

// Bind publishes the keys an ObjectBucketClaim gives its consumers, so a
// consumer's own mapping keeps working, plus endpoint: the internal URL. It
// refuses, publishing nothing, when a key a consumer needs is missing.
func (p *Provider) Bind(ctx context.Context, svc *servicesv1beta1.HearthService) (provider.Binding, error) {
	none := provider.Params(svc.Spec.Parameters)["binding"] == bindingNone
	d, err := p.read(ctx, svc, !none)
	if err != nil {
		return provider.Binding{}, err
	}
	if none {
		return provider.Binding{Endpoint: d.hostPort(), None: true}, nil
	}
	scheme := "http"
	if d.port == "443" {
		scheme = "https"
	}
	data := map[string][]byte{
		"BUCKET_HOST":           []byte(d.host),
		"BUCKET_NAME":           []byte(d.bucket),
		"AWS_ACCESS_KEY_ID":     d.accessKey,
		"AWS_SECRET_ACCESS_KEY": d.secretKey,
		"endpoint":              []byte(scheme + "://" + d.hostPort()),
	}
	if d.port != "" {
		data["BUCKET_PORT"] = []byte(d.port)
	}
	if d.region != "" {
		data["BUCKET_REGION"] = []byte(d.region)
	}
	return provider.Binding{Endpoint: d.hostPort(), Data: data}, nil
}

var _ provider.Provisioner = (*Provider)(nil)
