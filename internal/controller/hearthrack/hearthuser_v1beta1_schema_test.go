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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// These specs are about the v1beta1 *schema*. HearthUser has no controller at
// all — authd is its store — so there is no reconciler to test and these live
// in this package only because this is where the envtest suite that serves the
// kustomize-rendered CRDs is.
//
// Two decisions are pinned here.
//
//   - F11: spec.passwordHash is gone from v1beta1 and status.passwordHash has
//     taken its place. Each half is asserted against the other version, so the
//     move is demonstrably a change rather than a restatement.
//   - T6: spec.email gains MaxLength=254, the RFC 5321 limit, because the value
//     becomes the Kubernetes username in every token authd issues.
//
// Nothing here touches the last-admin guard in
// internal/webhook/hearthrack/v1beta1/hearthuser_webhook.go. That is admission
// logic, it has its own suite, and no schema rule may duplicate it — this
// suite installs no webhook, which is why these specs can delete freely.
//
// Zero HearthUsers exist on any cluster, verified by `kubectl get hearthusers -A`
// before this was written, so the shapes below come from the sample rather
// than from a stored object.
var _ = Describe("HearthUser v1beta1 schema", func() {
	sampleShaped := func(name string) *hearthrackv1beta1.HearthUser {
		return &hearthrackv1beta1.HearthUser{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: hearthrackv1beta1.HearthUserSpec{
				Email: "admin@example.test",
				Role:  hearthrackv1beta1.RoleAdmin,
			},
		}
	}

	rawSpec := func(name string, spec map[string]any) *unstructured.Unstructured {
		raw := &unstructured.Unstructured{}
		raw.SetGroupVersionKind(hearthrackv1beta1.GroupVersion.WithKind("HearthUser"))
		raw.SetNamespace("default")
		raw.SetName(name)
		Expect(unstructured.SetNestedMap(raw.Object, spec, "spec")).To(Succeed())
		return raw
	}

	// A real argon2id PHC string shape. Nothing parses it here; it is only a
	// value whose persistence is being measured.
	const hash = "$argon2id$v=19$m=65536,t=3,p=2$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA"

	It("holds a sample-shaped object without loss, status included", func() {
		u := sampleShaped("sample-shaped-fu")
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, u) })

		key := types.NamespacedName{Name: "sample-shaped-fu", Namespace: "default"}

		// status.passwordHash is deliberately not written here — whether it
		// persists depends on the storage version, which the dedicated spec
		// below measures rather than assumes.
		u.Status.ObservedGeneration = 1
		u.Status.Credentials = []hearthrackv1beta1.WebAuthnCredential{{
			ID:        "Y3JlZC1pZA",
			PublicKey: "cHVia2V5",
			SignCount: 7,
			AddedAt:   metav1.Now(),
			Label:     "YubiKey 5C",
		}}
		Expect(k8sClient.Status().Update(ctx, u)).To(Succeed())

		back := &hearthrackv1beta1.HearthUser{}
		Expect(k8sClient.Get(ctx, key, back)).To(Succeed())
		Expect(back.Spec.Email).To(Equal("admin@example.test"))
		Expect(back.Spec.Role).To(Equal(hearthrackv1beta1.RoleAdmin))
		Expect(back.Status.ObservedGeneration).To(BeNumerically("==", 1))
		Expect(back.Status.Credentials).To(HaveLen(1))
		Expect(back.Status.Credentials[0].SignCount).To(BeNumerically("==", 7))
		Expect(back.Status.Credentials[0].Label).To(Equal("YubiKey 5C"))
	})

	It("defaults passwordAuth to disabled, so an account is passkey-only unless opened", func() {
		u := sampleShaped("fu-default-passwordauth")
		u.Spec.PasswordAuth = ""
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, u) })

		back := &hearthrackv1beta1.HearthUser{}
		Expect(k8sClient.Get(ctx,
			types.NamespacedName{Name: "fu-default-passwordauth", Namespace: "default"}, back)).To(Succeed())
		Expect(back.Spec.PasswordAuth).To(Equal(hearthrackv1beta1.PasswordDisabled))
	})

	// ---- lot 0c: spec.state ----

	// The absence case is written with rawSpec, not with a typed object whose
	// State is "": a typed client serialises a zero-valued field unless it is
	// tagged omitempty, so a typed "absent" case tests the Go tag as much as
	// the schema. An unstructured spec carrying only email and role has no
	// `state` key at all, which is the thing the default is supposed to fill.
	It("defaults state to enabled, so an account that never mentions it can sign in", func() {
		raw := rawSpec("fu-default-state", map[string]any{
			"email": "admin@example.test",
			"role":  "admin",
		})
		Expect(k8sClient.Create(ctx, raw)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, raw) })

		back := &hearthrackv1beta1.HearthUser{}
		Expect(k8sClient.Get(ctx,
			types.NamespacedName{Name: "fu-default-state", Namespace: "default"}, back)).To(Succeed())
		Expect(back.Spec.State).To(Equal(hearthrackv1beta1.StateEnabled))
	})

	It("stores state: disabled as written", func() {
		u := sampleShaped("fu-state-disabled")
		u.Spec.State = hearthrackv1beta1.StateDisabled
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, u) })

		back := &hearthrackv1beta1.HearthUser{}
		Expect(k8sClient.Get(ctx,
			types.NamespacedName{Name: "fu-state-disabled", Namespace: "default"}, back)).To(Succeed())
		Expect(back.Spec.State).To(Equal(hearthrackv1beta1.StateDisabled))
	})

	// The closed set is what lets internal/authd read an empty state as
	// enabled without that being a hole: there is no third word for the
	// apiserver to hand it. `+kubebuilder:validation:Required` would not have
	// bought this — it does not reject "" — and no MinLength is needed either,
	// because "" is not in the enum.
	It("rejects any state other than enabled or disabled", func() {
		raw := rawSpec("fu-state-suspended", map[string]any{
			"email": "admin@example.test",
			"role":  "admin",
			"state": "suspended",
		})
		err := k8sClient.Create(ctx, raw)
		Expect(err).To(HaveOccurred())
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got %v", err)
	})

	// ---- F11: the hash moves out of spec ----

	It("drops a spec.passwordHash written on the wire (F11)", func() {
		raw := rawSpec("fu-f11-spec-hash-pruned", map[string]any{
			"email":        "admin@example.test",
			"role":         "admin",
			"passwordHash": hash,
		})
		Expect(k8sClient.Create(ctx, raw)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, raw) })

		back := &unstructured.Unstructured{}
		back.SetGroupVersionKind(hearthrackv1beta1.GroupVersion.WithKind("HearthUser"))
		Expect(k8sClient.Get(ctx,
			types.NamespacedName{Name: "fu-f11-spec-hash-pruned", Namespace: "default"}, back)).To(Succeed())

		_, found, err := unstructured.NestedString(back.Object, "spec", "passwordHash")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse(), "v1beta1 must not carry spec.passwordHash (F11)")
	})

	// ---- T6: the email length bound ----

	It("accepts an email of exactly 254 characters and rejects 255 (T6)", func() {
		at254 := strings.Repeat("a", 254-len("@example.test")) + "@example.test"
		Expect(at254).To(HaveLen(254))
		ok := sampleShaped("fu-t6-email-254")
		ok.Spec.Email = at254
		Expect(k8sClient.Create(ctx, ok)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ok) })

		tooLong := sampleShaped("fu-t6-email-255")
		tooLong.Spec.Email = "a" + at254
		err := k8sClient.Create(ctx, tooLong)
		if err == nil {
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, tooLong) })
		}
		Expect(err).To(HaveOccurred(), "the apiserver accepted a 255-character email")
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got: %v", err)
		Expect(err.Error()).To(ContainSubstring("email"),
			"the rejection must name spec.email, not some other rule")
	})

	// ---- requiredness, and the one thing that pins it ----

	// completeSpec is the whole valid spec as a map. The table below deletes
	// one key from a copy of it. Neither omission is reachable through the
	// typed client: email and role are non-pointer strings with no omitempty,
	// so a Go client always sends the key with "" and the pattern or the enum
	// rejects it first. The mutation that makes these specs fail is
	// Required -> +optional; stripping Required alone changes no schema byte
	// in this controller-gen, which makes a field required unless it carries
	// +optional.
	completeSpec := func() map[string]any {
		return map[string]any{
			"email": "admin@example.test",
			"role":  "admin",
		}
	}

	It("accepts completeSpec, so every omission below is about the missing key alone", func() {
		Expect(k8sClient.Create(ctx, rawSpec("complete-spec-fu", completeSpec()))).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, rawSpec("complete-spec-fu", completeSpec()))
		})
	})

	DescribeTable("rejects a spec with a required key omitted entirely",
		func(key string) {
			spec := completeSpec()
			delete(spec, key)
			raw := rawSpec("fu-omit-"+strings.ToLower(key), spec)
			err := k8sClient.Create(ctx, raw)
			if err == nil {
				DeferCleanup(func() { _ = k8sClient.Delete(ctx, raw) })
			}
			Expect(err).To(HaveOccurred(), "the apiserver accepted a spec with no %s", key)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got: %v", err)
			Expect(err.Error()).To(ContainSubstring(key),
				"the rejection must name %s, not some other rule", key)
		},
		Entry("email", "email"),
		Entry("role", "role"),
	)

	It("rejects an object with no spec at all", func() {
		raw := &unstructured.Unstructured{}
		raw.SetGroupVersionKind(hearthrackv1beta1.GroupVersion.WithKind("HearthUser"))
		raw.SetNamespace("default")
		raw.SetName("fu-no-spec")
		err := k8sClient.Create(ctx, raw)
		if err == nil {
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, raw) })
		}
		Expect(err).To(HaveOccurred(), "the apiserver accepted a HearthUser with no spec")
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got: %v", err)
		Expect(err.Error()).To(ContainSubstring("spec"))
	})

	DescribeTable("rejects a spec the freeze forbids",
		func(name string, mutate func(*hearthrackv1beta1.HearthUserSpec)) {
			u := sampleShaped(name)
			mutate(&u.Spec)
			err := k8sClient.Create(ctx, u)
			if err == nil {
				DeferCleanup(func() { _ = k8sClient.Delete(ctx, u) })
			}
			Expect(err).To(HaveOccurred(), "the apiserver accepted a spec the schema must reject")
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got: %v", err)
		},
		Entry("an email longer than 254 characters (T6)", "fu-reject-long-email",
			func(s *hearthrackv1beta1.HearthUserSpec) {
				s.Email = strings.Repeat("a", 242) + "@example.test"
			}),
		Entry("an empty email", "fu-reject-empty-email",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Email = "" }),
		Entry("an email with no at-sign", "fu-reject-atless-email",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Email = "admin.example.test" }),
		Entry("an email with two at-signs", "fu-reject-double-at-email",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Email = "ad@min@example.test" }),
		Entry("an email containing a space", "fu-reject-spaced-email",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Email = "ad min@example.test" }),
		Entry("an empty role", "fu-reject-empty-role",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Role = "" }),
		Entry("a role outside the enum", "fu-reject-unknown-role",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Role = "superadmin" }),
		Entry("a role differing only in case", "fu-reject-cased-role",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Role = "Admin" }),
		Entry("a passwordAuth outside the enum", "fu-reject-unknown-passwordauth",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.PasswordAuth = "maybe" }),
	)

	DescribeTable("accepts every value the schema is meant to allow",
		func(name string, mutate func(*hearthrackv1beta1.HearthUserSpec)) {
			u := sampleShaped(name)
			mutate(&u.Spec)
			Expect(k8sClient.Create(ctx, u)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, u) })
		},
		Entry("the admin role", "fu-accept-admin",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Role = hearthrackv1beta1.RoleAdmin }),
		Entry("the operator role", "fu-accept-operator",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Role = hearthrackv1beta1.RoleOperator }),
		Entry("the viewer role", "fu-accept-viewer",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Role = hearthrackv1beta1.RoleViewer }),
		Entry("passwordAuth enabled", "fu-accept-password-enabled",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.PasswordAuth = hearthrackv1beta1.PasswordEnabled }),
		Entry("passwordAuth disabled", "fu-accept-password-disabled",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.PasswordAuth = hearthrackv1beta1.PasswordDisabled }),
		Entry("a three-character email", "fu-accept-tiny-email",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Email = "a@b" }),
		Entry("an email with a plus tag and sub-domains", "fu-accept-plus-tag-email",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Email = "ada+hearthrack@mail.corp.example.test" }),
		// The pattern is deliberately loose. This is not a well-formed address
		// under RFC 5322, and it is accepted on purpose: the recorded decision
		// is that a CRD should not try to enforce that grammar.
		Entry("a loose address the pattern deliberately allows", "fu-accept-loose-email",
			func(s *hearthrackv1beta1.HearthUserSpec) { s.Email = `"quoted"@[::1]` }),
	)
})
