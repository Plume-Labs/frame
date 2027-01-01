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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// This spec is about the v1beta1 *schema*: the required fields and the verb
// enum are enforced by the apiserver from the CRD, so nothing but a real
// apiserver can show them working. It runs against the CRDs as kustomize
// renders them (renderedCRDPath), the same artefact the cluster installs.
//
// HearthTask has no controller — Task 4's recorder is the only
// writer — so there is nothing here but the schema.
//
// The three cases are expressed as a table, matching the plan's original
// table-driven form, rather than as Go subtests: a plain *testing.T case
// sharing this package's k8sClient would run as its own top-level Test
// function, and go test orders top-level tests by source file name — this
// file sorts before suite_test.go, so the case would run before BeforeSuite
// populates k8sClient and panic on a nil client. Wrapping the same cases in a
// DescribeTable makes Ginkgo register them into the one suite BeforeSuite
// guards, which is how every sibling schema test in this package avoids the
// same trap.
var _ = Describe("HearthTask v1beta1 schema", func() {
	// A task records an action that already happened, so the required
	// fields are the ones without which the record means nothing.
	DescribeTable("validates the fields without which the record means nothing",
		func(spec hearthrackv1beta1.HearthTaskSpec, wantErr bool) {
			obj := &hearthrackv1beta1.HearthTask{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "task-", Namespace: "default"},
				Spec:       spec,
			}
			err := k8sClient.Create(ctx, obj)
			if err == nil {
				DeferCleanup(func() { _ = k8sClient.Delete(ctx, obj) })
			}
			if wantErr {
				Expect(err).To(HaveOccurred(), "apiserver accepted a spec it should reject")
			} else {
				Expect(err).NotTo(HaveOccurred(), "apiserver rejected a valid spec: %v", err)
			}
		},
		Entry("minimal", hearthrackv1beta1.HearthTaskSpec{
			User: "alice@example.com", Verb: "patch",
			Target: hearthrackv1beta1.ObjectRef{Resource: "nodes", Name: "w2"},
		}, false),
		Entry("no user", hearthrackv1beta1.HearthTaskSpec{
			Verb: "patch", Target: hearthrackv1beta1.ObjectRef{Resource: "nodes", Name: "w2"},
		}, true),
		Entry("unknown verb", hearthrackv1beta1.HearthTaskSpec{
			User: "alice@example.com", Verb: "get",
			Target: hearthrackv1beta1.ObjectRef{Resource: "nodes", Name: "w2"},
		}, true),
	)

	// Spec is `+required` precisely so a raw create with no spec key at all —
	// not reachable through the typed client above, since a Go client always
	// serialises a non-pointer struct field regardless of the json tag — is
	// rejected rather than silently producing a HearthTask with no user, verb
	// or target: exactly the "record that means nothing" the type's own doc
	// comment argues against. Modelled on HearthUser's "rejects an object with
	// no spec at all" spec.
	It("rejects an object with no spec at all", func() {
		raw := &unstructured.Unstructured{}
		raw.SetGroupVersionKind(hearthrackv1beta1.GroupVersion.WithKind("HearthTask"))
		raw.SetNamespace("default")
		raw.SetGenerateName("task-no-spec-")
		err := k8sClient.Create(ctx, raw)
		if err == nil {
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, raw) })
		}
		Expect(err).To(HaveOccurred(), "the apiserver accepted a HearthTask with no spec")
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got: %v", err)
		Expect(err.Error()).To(ContainSubstring("spec"),
			"the rejection must name spec, not some other rule")
	})

	// Asserted through a round trip against a real apiserver, not on the Go
	// struct, because that is the only thing that can fail. A CRD that was not
	// regenerated *prunes* an unknown field silently: the create succeeds and
	// the value comes back empty. `subresource: ""` on the read is exactly what
	// a forgotten `make manifests` looks like, and nothing else in the tree
	// would notice it.
	It("stores target.subresource, so an exec is not recorded as a pod create", func() {
		obj := &hearthrackv1beta1.HearthTask{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "task-exec-", Namespace: "default"},
			Spec: hearthrackv1beta1.HearthTaskSpec{
				User: "alice@example.com",
				Verb: "create",
				Target: hearthrackv1beta1.ObjectRef{
					Resource: "pods", Namespace: "acme", Name: "api-0", Subresource: "exec",
				},
			},
		}
		Expect(k8sClient.Create(ctx, obj)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, obj) })

		back := &hearthrackv1beta1.HearthTask{}
		Expect(k8sClient.Get(ctx,
			types.NamespacedName{Name: obj.Name, Namespace: "default"}, back)).To(Succeed())
		Expect(back.Spec.Target.Subresource).To(Equal("exec"),
			"the apiserver pruned it — config/crd/bases was not regenerated")
	})
})
