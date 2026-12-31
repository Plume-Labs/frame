// Package bucketclaim holds what the providers share about a Rook
// ObjectBucketClaim: it is data, so it carries no owner reference, is kept
// through a Helm prune, and is labelled for its HearthService.
package bucketclaim

import (
	"context"
	"encoding/json"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
)

// The manager holds get, create and patch on the claim, never delete.
//
// +kubebuilder:rbac:groups=objectbucket.io,resources=objectbucketclaims,verbs=get;create;patch

var GVK = schema.GroupVersionKind{Group: "objectbucket.io", Version: "v1alpha1", Kind: "ObjectBucketClaim"}

const (
	// Class is the StorageClass of every claim made or accepted.
	Class = "ceph-bucket"
	// OwnerLabel marks an object as a HearthService's.
	OwnerLabel = "services.hearthrack.com/hearthservice"
	// KeepAnnotation keeps the object through a Helm prune or uninstall.
	KeepAnnotation = "helm.sh/resource-policy"
	KeepValue      = "keep"
)

// New is an empty claim object named name in svc's namespace.
func New(svc *servicesv1beta1.HearthService, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(GVK)
	u.SetName(name)
	u.SetNamespace(svc.Namespace)
	return u
}

// Merge applies a JSON merge patch.
func Merge(ctx context.Context, c client.Client, obj *unstructured.Unstructured, body map[string]any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.Patch(ctx, obj, client.RawPatch(types.MergePatchType, raw))
}

// Ensure creates the claim if it is not there, with generateBucketName as given.
// created says whether this call made it: false means it already existed.
func Ensure(ctx context.Context, c client.Client, svc *servicesv1beta1.HearthService, name, generateBucketName string) (created bool, err error) {
	obc := New(svc, name)
	err = c.Get(ctx, client.ObjectKeyFromObject(obc), obc)
	if err == nil || !apierrors.IsNotFound(err) {
		return false, err
	}
	obc.SetLabels(map[string]string{OwnerLabel: svc.Name})
	obc.SetAnnotations(map[string]string{KeepAnnotation: KeepValue})
	obc.Object["spec"] = map[string]any{"generateBucketName": generateBucketName, "storageClassName": Class}
	if err := c.Create(ctx, obc); err != nil {
		return false, err
	}
	return true, nil
}

// Keep labels and protects an existing claim: its storage class deletes the
// bucket with the claim. It returns the other HearthService that owns it, if
// any, and then writes nothing.
func Keep(ctx context.Context, c client.Client, svc *servicesv1beta1.HearthService, name string) (foreignOwner string, err error) {
	obc := New(svc, name)
	if err := c.Get(ctx, client.ObjectKeyFromObject(obc), obc); err != nil {
		return "", fmt.Errorf("reading it: %w", err)
	}
	owner := obc.GetLabels()[OwnerLabel]
	if owner != "" && owner != svc.Name {
		return owner, nil
	}
	if obc.GetAnnotations()[KeepAnnotation] == KeepValue && owner == svc.Name {
		return "", nil
	}
	err = Merge(ctx, c, obc, map[string]any{"metadata": map[string]any{
		"labels":      map[string]any{OwnerLabel: svc.Name},
		"annotations": map[string]any{KeepAnnotation: KeepValue},
	}})
	if err != nil {
		return "", fmt.Errorf("marking it: %w", err)
	}
	return "", nil
}
