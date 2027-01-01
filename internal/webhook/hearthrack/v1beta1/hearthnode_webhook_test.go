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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	// TODO (user): Add any additional imports if needed
)

var _ = Describe("HearthNode Webhook", func() {
	var (
		obj       *hearthrackv1beta1.HearthNode
		oldObj    *hearthrackv1beta1.HearthNode
		validator HearthNodeCustomValidator
		defaulter HearthNodeCustomDefaulter
	)

	BeforeEach(func() {
		obj = &hearthrackv1beta1.HearthNode{}
		oldObj = &hearthrackv1beta1.HearthNode{}
		validator = HearthNodeCustomValidator{}
		Expect(validator).NotTo(BeNil(), "Expected validator to be initialized")
		defaulter = HearthNodeCustomDefaulter{}
		Expect(defaulter).NotTo(BeNil(), "Expected defaulter to be initialized")
		Expect(oldObj).NotTo(BeNil(), "Expected oldObj to be initialized")
		Expect(obj).NotTo(BeNil(), "Expected obj to be initialized")
	})

	AfterEach(func() {
		// TODO (user): Add any teardown logic common to all tests
	})

	Context("When creating HearthNode under Defaulting Webhook", func() {
		// TODO (user): Add logic for defaulting webhooks
		// Example:
		// It("Should apply defaults when a required field is empty", func() {
		//     By("simulating a scenario where defaults should be applied")
		//     obj.SomeFieldWithDefault = ""
		//     By("calling the Default method to apply defaults")
		//     defaulter.Default(ctx, obj)
		//     By("checking that the default values are set")
		//     Expect(obj.SomeFieldWithDefault).To(Equal("default_value"))
		// })
	})

	Context("When creating or updating HearthNode under Validating Webhook", func() {
		// HearthNode classifies a node; it no longer provisions one (the Talos
		// path and spec.disk are gone). The network block is descriptive, so
		// nothing in it is required, but whatever is given must be well-formed.
		It("admits a node carrying nothing but an IP", func() {
			obj.Spec = hearthrackv1beta1.HearthNodeSpec{IP: "192.168.10.10"}
			Expect(validator.ValidateCreate(ctx, obj)).To(BeNil())
		})

		It("rejects a node whose IP is not an IP", func() {
			obj.Spec = hearthrackv1beta1.HearthNodeSpec{IP: "worker-01"}
			Expect(validator.ValidateCreate(ctx, obj)).Error().To(HaveOccurred())
		})

		It("checks the shape of any network detail given", func() {
			obj.Spec = hearthrackv1beta1.HearthNodeSpec{
				IP:      "192.168.10.10",
				Network: hearthrackv1beta1.NetworkSpec{DNS: []string{"not-an-ip"}},
			}
			Expect(validator.ValidateCreate(ctx, obj)).Error().To(HaveOccurred())
		})

		It("admits a partial network block, which the Talos path used to refuse", func() {
			obj.Spec = hearthrackv1beta1.HearthNodeSpec{
				IP:      "192.168.10.10",
				Network: hearthrackv1beta1.NetworkSpec{Address: "192.168.10.10/24"},
			}
			Expect(validator.ValidateCreate(ctx, obj)).To(BeNil())
		})

		It("applies the same checks on update", func() {
			oldObj.Spec = hearthrackv1beta1.HearthNodeSpec{IP: "192.168.10.10"}
			obj.Spec = hearthrackv1beta1.HearthNodeSpec{
				IP:      "192.168.10.10",
				Network: hearthrackv1beta1.NetworkSpec{DNS: []string{"not-an-ip"}},
			}
			Expect(validator.ValidateUpdate(ctx, oldObj, obj)).Error().To(HaveOccurred())

			obj.Spec = hearthrackv1beta1.HearthNodeSpec{
				IP:      "192.168.10.10",
				Network: hearthrackv1beta1.NetworkSpec{DNS: []string{"1.1.1.1"}},
			}
			Expect(validator.ValidateUpdate(ctx, oldObj, obj)).To(BeNil())
		})
	})

})
