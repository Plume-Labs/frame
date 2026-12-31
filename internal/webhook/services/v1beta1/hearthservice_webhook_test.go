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
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
	"github.com/hearthrack/hearthrack/internal/services/provider/cache"
	"github.com/hearthrack/hearthrack/internal/services/provider/inference"
)

// Through the real apiserver: the CRD's own schema, and the delete guard behind
// it, are what stands between a console edit and a bad catalog.
var _ = Describe("InferenceModel", func() {
	valid := func(name string) *servicesv1beta1.InferenceModel {
		return &servicesv1beta1.InferenceModel{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       servicesv1beta1.InferenceModelSpec{WeightsMiB: 1000, Layers: 1, KVHeads: 1, HeadDim: 1},
		}
	}

	It("refuses what llama.cpp would not take", func() {
		bad := valid("bad-kv")
		bad.Spec.KVCacheType = "q2_k"
		Expect(k8sClient.Create(ctx, bad)).To(MatchError(ContainSubstring("kvCacheType")))

		lonely := valid("lonely-message")
		lonely.Spec.ReasoningBudgetMessage = "stop"
		Expect(k8sClient.Create(ctx, lonely)).To(MatchError(ContainSubstring("needs reasoningBudget")))
	})

	It("deletes a model nothing serves", func() {
		m := valid("idle")
		Expect(k8sClient.Create(ctx, m)).To(Succeed())
		Expect(k8sClient.Delete(ctx, m)).To(Succeed())
	})

	It("refuses an instance of a model that is not in the catalog", func() {
		Expect(k8sClient.Create(ctx, &servicesv1beta1.HearthService{
			ObjectMeta: metav1.ObjectMeta{Name: "uses-nothing", Namespace: "default"},
			Spec: servicesv1beta1.HearthServiceSpec{
				Type: "inference", ServiceClass: "HIGH",
				Parameters: map[string]hearthrackv1beta1.ParameterValue{"model": "not-there"},
			},
		})).To(MatchError(ContainSubstring("known models are")))
	})

	It("keeps a model an instance serves", func() {
		svc := &servicesv1beta1.HearthService{
			ObjectMeta: metav1.ObjectMeta{Name: "uses-served", Namespace: "default"},
			Spec: servicesv1beta1.HearthServiceSpec{
				Type:         "inference",
				ServiceClass: "HIGH",
				Parameters: map[string]hearthrackv1beta1.ParameterValue{
					"model": "llama-3.1-8b-instruct",
				},
			},
		}
		Expect(k8sClient.Create(ctx, svc)).To(Succeed())

		held := valid("llama-3.1-8b-instruct")
		// Dry run: a try made before the webhook sees the instance must not delete the model.
		Eventually(func() error { return k8sClient.Delete(ctx, held, client.DryRunAll) }).
			Should(MatchError(ContainSubstring("default/uses-served")))
		Expect(k8sClient.Delete(ctx, svc)).To(Succeed())
	})
})

var _ = Describe("HearthService Webhook", func() {
	var (
		obj       *servicesv1beta1.HearthService
		oldObj    *servicesv1beta1.HearthService
		validator HearthServiceCustomValidator
		denied    error
	)

	BeforeEach(func() {
		denied = nil
		obj = &servicesv1beta1.HearthService{}
		oldObj = &servicesv1beta1.HearthService{}
		validator = HearthServiceCustomValidator{
			// nil client, nil apiReader: the validator only calls Size and
			// ParameterSchema, never Reconcile or Bind, so nothing here
			// dereferences either.
			Registry:  provider.NewRegistry(inference.New(7680, nil, nil), cache.New(nil, nil)),
			Authorize: func(context.Context) error { return denied },
		}
	})

	valid := func() servicesv1beta1.HearthServiceSpec {
		return servicesv1beta1.HearthServiceSpec{
			Type: "inference",
			Parameters: map[string]hearthrackv1beta1.ParameterValue{
				"model":         "llama-3.1-8b-instruct",
				"contextLength": "8192",
			},
			ServiceClass: "HIGH",
		}
	}

	It("refuses a binding Secret that collides with the cache provider's auth Secret", func() {
		obj.Name = "jobs"
		obj.Spec = servicesv1beta1.HearthServiceSpec{
			Type:       "cache",
			Parameters: map[string]hearthrackv1beta1.ParameterValue{"profile": "cache", "maxMemory": "64Mi"},
			Binding:    servicesv1beta1.BindingSpec{SecretName: "jobs-valkey-auth"},
		}
		_, err := validator.ValidateCreate(ctx, obj)
		Expect(err).To(MatchError(ContainSubstring("collides")))
	})

	It("lets only who may write the catalog change what an inference instance runs", func() {
		denied = errors.New("not an administrator")
		obj.Spec, oldObj.Spec = valid(), valid()
		_, err := validator.ValidateCreate(ctx, obj)
		Expect(err).To(MatchError(denied))
		obj.Spec.Parameters["contextLength"] = "4096"
		_, err = validator.ValidateUpdate(ctx, oldObj, obj)
		Expect(err).To(MatchError(denied))

		By("the machine it runs on included, and what deleting it deletes")
		for _, edit := range []func(*servicesv1beta1.HearthServiceSpec){
			func(s *servicesv1beta1.HearthServiceSpec) { s.ServiceClass = "LOW" },
			func(s *servicesv1beta1.HearthServiceSpec) { s.DeletionPolicy = "Delete" },
		} {
			obj.Spec = valid()
			edit(&obj.Spec)
			_, err = validator.ValidateUpdate(ctx, oldObj, obj)
			Expect(err).To(MatchError(denied))
		}

		By("but not the controller's own writes, nor another type's")
		obj.Spec = valid()
		obj.Labels = map[string]string{"a": "b"}
		_, err = validator.ValidateUpdate(ctx, oldObj, obj)
		Expect(err).NotTo(HaveOccurred())
		obj.Spec = servicesv1beta1.HearthServiceSpec{
			Type:       "cache",
			Parameters: map[string]hearthrackv1beta1.ParameterValue{"profile": "cache", "maxMemory": "64Mi"},
		}
		_, err = validator.ValidateCreate(ctx, obj)
		Expect(err).NotTo(HaveOccurred())
	})

	It("asks the API server who that is", func() {
		user, err := testEnv.AddUser(envtest.User{Name: "someone"}, nil)
		Expect(err).NotTo(HaveOccurred())
		c, err := client.New(user.Config(), client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		services, models := []string{"hearthservices"}, []string{"inferencemodels"}
		grant := func(name string, resources []string) {
			Expect(k8sClient.Create(ctx, &rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{Name: name},
				Rules: []rbacv1.PolicyRule{{
					APIGroups: []string{"services.hearthrack.com"}, Resources: resources, Verbs: []string{"create", "update"},
				}},
			})).To(Succeed())
			Expect(k8sClient.Create(ctx, &rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: name},
				RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
				Subjects:   []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: "someone"}},
			})).To(Succeed())
		}
		create := func() error {
			return c.Create(ctx, &servicesv1beta1.HearthService{
				ObjectMeta: metav1.ObjectMeta{Name: "someones", Namespace: "default"},
				Spec:       valid(),
			}, client.DryRunAll)
		}
		grant("operator", services)
		Eventually(create).Should(MatchError(ContainSubstring("only whoever may update inferencemodels")))
		grant("administrator", models)
		Eventually(create).Should(Or(Succeed(), MatchError(ContainSubstring("is not a model this provider serves"))))
	})

	It("does not size again what nobody is resizing", func() {
		// 70B cannot fit: a model edited under a running instance looks like this.
		oldObj.Spec = valid()
		oldObj.Spec.Parameters["model"] = "llama-3.1-70b-instruct"
		obj.Spec = oldObj.Spec
		obj.Labels = map[string]string{"a": "b"}
		_, err := validator.ValidateUpdate(ctx, oldObj, obj)
		Expect(err).NotTo(HaveOccurred())

		moved := obj.DeepCopy()
		moved.Spec.Parameters = map[string]hearthrackv1beta1.ParameterValue{"model": "llama-3.1-70b-instruct", "contextLength": "1024"}
		_, err = validator.ValidateUpdate(ctx, oldObj, moved)
		Expect(err).To(MatchError(ContainSubstring("weights alone")))
	})

	It("asks the provider where a new model may go", func() {
		m := &servicesv1beta1.InferenceModel{ObjectMeta: metav1.ObjectMeta{Name: "placed"}, Spec: servicesv1beta1.InferenceModelSpec{
			WeightsMiB: 100, Layers: 1, KVHeads: 1, HeadDim: 1, HFRepo: "example/placed-GGUF:Q4_K_M",
		}}
		Expect(k8sClient.Create(ctx, m)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, m)).To(Succeed()) })
		spec := valid()
		spec.Parameters = map[string]hearthrackv1beta1.ParameterValue{"model": "placed", "placement": "cpu"}
		Expect(k8sClient.Create(ctx, &servicesv1beta1.HearthService{
			ObjectMeta: metav1.ObjectMeta{Name: "placed", Namespace: "default"}, Spec: spec,
		}, client.DryRunAll)).To(MatchError(ContainSubstring("not set aside for new models")))
		tried := m.DeepCopy()
		tried.ObjectMeta = metav1.ObjectMeta{Name: "tried", Annotations: map[string]string{inference.TryAsAnnotation: "default/LOW/cpu"}}
		w := &recordWarnings{}
		c := *cfg
		c.WarningHandler = w
		k, err := client.New(&c, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		Expect(k.Create(ctx, tried, client.DryRunAll)).To(Succeed())
		Expect(w.got).To(ContainElement(ContainSubstring("not set aside for new models")))
	})

	It("lets the finalizer go whatever the catalog says", func() {
		oldObj.Spec = valid()
		obj.Spec = valid()
		obj.Spec.Parameters["model"] = "llama-3.1-70b-instruct"
		now := metav1.Now()
		obj.DeletionTimestamp = &now
		_, err := validator.ValidateUpdate(ctx, oldObj, obj)
		Expect(err).NotTo(HaveOccurred())
	})

	It("admits a service that fits", func() {
		obj.Spec = valid()
		Expect(validator.ValidateCreate(ctx, obj)).To(BeNil())
	})

	It("refuses a type no provider answers to, and names the ones that exist", func() {
		obj.Spec = valid()
		obj.Spec.Type = "infrence"
		_, err := validator.ValidateCreate(ctx, obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("inference"))
	})

	It("refuses parameters the provider's schema rejects", func() {
		obj.Spec = valid()
		delete(obj.Spec.Parameters, "model")
		_, err := validator.ValidateCreate(ctx, obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("model"))
	})

	It("refuses an instance that cannot fit, at admission rather than at runtime", func() {
		obj.Spec = valid()
		obj.Spec.Parameters["contextLength"] = "32768"
		_, err := validator.ValidateCreate(ctx, obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("7680Mi"))
	})

	It("applies the same rules on update", func() {
		oldObj.Spec = valid()
		obj.Spec = valid()
		obj.Spec.Parameters["contextLength"] = "32768"
		_, err := validator.ValidateUpdate(ctx, oldObj, obj)
		Expect(err).To(HaveOccurred())
	})

	It("refuses to change the type of an existing service", func() {
		// The provisioned workload belongs to the old provider; switching type
		// would orphan it with nothing left that knows how to clean it up.
		oldObj.Spec = valid()
		obj.Spec = valid()
		obj.Spec.Type = "database"
		_, err := validator.ValidateUpdate(ctx, oldObj, obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("immutable"))
	})

	It("refuses to rename the claim or change the binding of an objects service that has served, and only then", func() {
		for _, key := range []string{"claimName", "binding"} {
			oldObj.Status.Binding.Endpoint = ""
			oldObj.Spec = servicesv1beta1.HearthServiceSpec{Type: "objects", Parameters: map[string]hearthrackv1beta1.ParameterValue{"claimName": "a"}}
			obj.Spec = *oldObj.Spec.DeepCopy()
			obj.Spec.Parameters[key] = "none"
			if key == "claimName" {
				obj.Spec.Parameters[key] = "b"
			}
			// The test registry knows no objects provider: only the immutability is judged.
			_, err := validator.ValidateUpdate(ctx, oldObj, obj)
			if err != nil {
				Expect(err.Error()).NotTo(ContainSubstring("immutable"))
			}
			oldObj.Status.Binding.Endpoint = "rgw.svc:80"
		}
		for _, key := range []string{"claimName", "binding"} {
			oldObj.Spec = servicesv1beta1.HearthServiceSpec{Type: "objects", Parameters: map[string]hearthrackv1beta1.ParameterValue{"claimName": "a", "binding": "none"}}
			obj.Spec = *oldObj.Spec.DeepCopy()
			obj.Spec.Parameters[key] = "b"
			_, err := validator.ValidateUpdate(ctx, oldObj, obj)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable"))
		}
	})

	It("allows deletion", func() {
		obj.Spec = valid()
		Expect(validator.ValidateDelete(ctx, obj)).Error().NotTo(HaveOccurred())
	})
})
