package v1beta1

import (
	"context"
	"os"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
)

func TestDeletingAModelSomethingServesIsRefused(t *testing.T) {
	s := runtime.NewScheme()
	if err := servicesv1beta1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	serving := func(name, kind string) *servicesv1beta1.HearthService {
		return &servicesv1beta1.HearthService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop"},
			Spec: servicesv1beta1.HearthServiceSpec{
				Type:       kind,
				Parameters: map[string]hearthrackv1beta1.ParameterValue{"model": "served"},
			},
		}
	}
	v := InferenceModelCustomValidator{Reader: fake.NewClientBuilder().WithScheme(s).
		WithObjects(serving("llm", "inference"), serving("other", "postgres")).Build()}
	model := func(name string) *servicesv1beta1.InferenceModel {
		return &servicesv1beta1.InferenceModel{ObjectMeta: metav1.ObjectMeta{Name: name}}
	}

	if _, err := v.ValidateDelete(context.Background(), model("served")); err == nil ||
		err.Error() != "inference model served is served by shop/llm" {
		t.Fatalf("got %v", err)
	}
	if _, err := v.ValidateDelete(context.Background(), model("idle")); err != nil {
		t.Fatalf("an unused model: %v", err)
	}
}

var _ = Describe("The estimate", func() {
	estimate := func(o client.Object) (string, error) {
		c, w := *cfg, &recordWarnings{}
		c.WarningHandler = w
		k, err := client.New(&c, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		err = k.Create(ctx, o, client.DryRunAll)
		return strings.Join(w.got, "\n"), err
	}
	model := func(weights int64) *servicesv1beta1.InferenceModel {
		return &servicesv1beta1.InferenceModel{
			ObjectMeta: metav1.ObjectMeta{Name: "estimated"},
			Spec: servicesv1beta1.InferenceModelSpec{
				WeightsMiB: weights, Layers: 32, KVHeads: 8, HeadDim: 128, ContextLength: 8192,
			},
		}
	}

	It("takes a pinned model whole, or not at all", func() {
		pinned := func(repo, revision, file string) error {
			m := model(3000)
			m.Spec.Image = "ghcr.io/ggml-org/llama.cpp@sha256:" + strings.Repeat("0", 64)
			m.Spec.HFRepo, m.Spec.HFRevision, m.Spec.HFFile = repo, revision, file
			_, err := estimate(m)
			return err
		}
		const repo = "org/m-GGUF:Q4_K_M"
		commit := strings.Repeat("a", 40)
		Expect(pinned(repo, commit, "Q4/m-00001-of-00002.gguf")).To(Succeed())
		Expect(pinned(repo, commit, "")).To(MatchError(ContainSubstring("go together")))
		Expect(pinned(repo, "", "m.gguf")).To(MatchError(ContainSubstring("go together")))
		Expect(pinned("", commit, "m.gguf")).To(MatchError(ContainSubstring("go together")))
		Expect(pinned(repo, "main", "m.gguf")).NotTo(Succeed())
		Expect(pinned(repo, commit, "../m.gguf")).NotTo(Succeed())
		Expect(pinned(repo, commit, "a b;c.gguf")).NotTo(Succeed())
		Expect(pinned(repo, commit, "m-00002-of-00002.gguf")).To(MatchError(ContainSubstring("first of")))
	})

	// src/lib/inference-manager.test.ts reads these very texts.
	It("says what a model would take, and only on a dry run", func() {
		got, err := estimate(model(4696))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal("inference estimate: gpu 5720Mi of 7680Mi, memory 9392Mi, cpu 4"))
		got, err = estimate(model(7000))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(And(HavePrefix("inference estimate: does not fit: "), ContainSubstring("needs 8024Mi (7000Mi weights + 1024Mi KV cache) and the GPU has 7680Mi")))
		got, err = estimate(model(40000))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(And(HavePrefix("inference estimate: does not fit: "), ContainSubstring("needs 40000Mi for weights alone, and the GPU has 7680Mi")))
		Expect(k8sClient.Create(ctx, model(40000))).To(Succeed())
		Expect(k8sClient.Delete(ctx, model(40000))).To(Succeed())
	})
	It("says what an instance would take", func() {
		Eventually(func() (string, error) {
			return estimate(&servicesv1beta1.HearthService{
				ObjectMeta: metav1.ObjectMeta{Name: "estimated", Namespace: "default"},
				Spec: servicesv1beta1.HearthServiceSpec{
					Type: "inference", ServiceClass: "HIGH",
					Parameters: map[string]hearthrackv1beta1.ParameterValue{
						"model": "qwen2.5-7b-instruct", "contextLength": "8192", "threads": "12",
					},
				},
			})
		}).Should(MatchRegexp(`gpu \d+Mi of 7680Mi, memory \d+Mi, cpu 12$`))
	})
})

type recordWarnings struct{ got []string }

func (r *recordWarnings) HandleWarningHeader(_ int, _, text string) { r.got = append(r.got, text) }

var _ = Describe("InferenceModel extraArgs", func() {
	It("admits listed flags only, on create and on update", func() {
		model := &servicesv1beta1.InferenceModel{
			ObjectMeta: metav1.ObjectMeta{Name: "extra-args"},
			Spec: servicesv1beta1.InferenceModelSpec{
				WeightsMiB: 1, Layers: 1, KVHeads: 1, HeadDim: 1, ExtraArgs: []string{"--api-key", "x"},
			},
		}
		Expect(k8sClient.Create(ctx, model)).To(MatchError(ContainSubstring("not an admitted flag")))
		model.Spec.ExtraArgs = []string{"--jinja"}
		Expect(k8sClient.Create(ctx, model)).To(Succeed())
		model.Spec.ExtraArgs = []string{"--host", "x"}
		Expect(k8sClient.Update(ctx, model)).To(MatchError(ContainSubstring("not an admitted flag")))
	})

	It("takes an image by digest only", func() {
		Expect(k8sClient.Create(ctx, &servicesv1beta1.InferenceModel{
			ObjectMeta: metav1.ObjectMeta{Name: "by-tag"},
			Spec: servicesv1beta1.InferenceModelSpec{
				WeightsMiB: 1, Layers: 1, KVHeads: 1, HeadDim: 1, Image: "ghcr.io/ggml-org/llama.cpp:server-cuda",
			},
		})).To(MatchError(ContainSubstring("spec.image")))
	})

	It("admits the sample that adopts a server", func() {
		raw, err := os.ReadFile("../../../../config/samples/services_v1beta1_hearthservice_adopted.yaml")
		Expect(err).NotTo(HaveOccurred())
		docs := strings.Split(string(raw), "\n---\n")
		var model servicesv1beta1.InferenceModel
		Expect(yaml.UnmarshalStrict([]byte(docs[1]), &model)).To(Succeed())
		Expect(k8sClient.Create(ctx, &model)).To(Succeed())
		var svc servicesv1beta1.HearthService
		Expect(yaml.UnmarshalStrict([]byte(docs[0]), &svc)).To(Succeed())
		svc.Namespace = "default"
		Expect(k8sClient.Create(ctx, &svc)).To(Succeed())
	})
})

var _ = Describe("InferenceModel strata", func() {
	model := func() (servicesv1beta1.HearthService, servicesv1beta1.InferenceModel) {
		raw, err := os.ReadFile("../../../../config/samples/services_v1beta1_hearthservice_strata.yaml")
		Expect(err).NotTo(HaveOccurred())
		docs := strings.Split(string(raw), "\n---\n")
		var svc servicesv1beta1.HearthService
		Expect(yaml.UnmarshalStrict([]byte(docs[1]), &svc)).To(Succeed())
		var m servicesv1beta1.InferenceModel
		Expect(yaml.UnmarshalStrict([]byte(docs[0]), &m)).To(Succeed())
		svc.Namespace = "default"
		return svc, m
	}

	DescribeTable("refuses what is not its engine's", func(edit func(*servicesv1beta1.InferenceModelSpec), want string) {
		_, m := model()
		edit(&m.Spec)
		Expect(k8sClient.Create(ctx, &m)).To(MatchError(ContainSubstring(want)))
	},
		Entry("no image", func(s *servicesv1beta1.InferenceModelSpec) { s.Image = "" }, "strata needs image and hostMemoryMiB"),
		Entry("no memory limit", func(s *servicesv1beta1.InferenceModelSpec) { s.HostMemoryMiB = 0 }, "strata needs image and hostMemoryMiB"),
		Entry("an image by tag", func(s *servicesv1beta1.InferenceModelSpec) { s.Image = "ghcr.io/niko1221/strata:cuda12" }, "spec.image"),
		Entry("llama.cpp's image", func(s *servicesv1beta1.InferenceModelSpec) {
			s.Image = "ghcr.io/ggml-org/llama.cpp@sha256:" + strings.Repeat("a", 64)
		}, "image is not of the model's engine"),
		Entry("Strata's image on llama.cpp", func(s *servicesv1beta1.InferenceModelSpec) { s.Strata = nil }, "image is not of the model's engine"),
		Entry("a family that is no name", func(s *servicesv1beta1.InferenceModelSpec) { s.Strata.Family = "--x" }, "spec.strata.family"),
		Entry("too many requests at once", func(s *servicesv1beta1.InferenceModelSpec) { s.Parallel = 9 }, "at most 8 requests"),
		Entry("a prefill it does not have", func(s *servicesv1beta1.InferenceModelSpec) { s.Strata.Prefill = 1000 }, "spec.strata.prefill"),
		Entry("a cache over its bound", func(s *servicesv1beta1.InferenceModelSpec) { s.Strata.ConversationCacheMiB = 65537 }, "spec.strata.conversationCacheMiB"),
		Entry("a cache larger than its memory", func(s *servicesv1beta1.InferenceModelSpec) { s.Strata.ConversationCacheMiB = 43008 }, "part of hostMemoryMiB"),
		Entry("parallel on another family", func(s *servicesv1beta1.InferenceModelSpec) { s.Parallel, s.Strata.Family = 2, "other" }, "family qwen4-35b-a3b"),
		Entry("MTP on another build", func(s *servicesv1beta1.InferenceModelSpec) { s.Strata.MTP, s.Strata.Model = true, "Compact" }, "family qwen4-35b-a3b"),
		Entry("kvCacheType", func(s *servicesv1beta1.InferenceModelSpec) { s.KVCacheType = "f16" }, "they are llama.cpp's"),
		Entry("cpuMoELayers", func(s *servicesv1beta1.InferenceModelSpec) { s.CPUMoELayers = 1 }, "they are llama.cpp's"),
		Entry("no thinking at all", func(s *servicesv1beta1.InferenceModelSpec) { s.ReasoningBudget = new(int32) }, "at least 1"),
		Entry("a budget without a limit", func(s *servicesv1beta1.InferenceModelSpec) { s.ReasoningBudget = new(int32(-1)) }, "at least 1"),
		Entry("a budget on another family", func(s *servicesv1beta1.InferenceModelSpec) {
			s.ReasoningBudget, s.Strata.Family = new(int32(2000)), "other"
		}, "family qwen4-35b-a3b"),
		Entry("reasoningBudgetMessage", func(s *servicesv1beta1.InferenceModelSpec) {
			s.ReasoningBudget, s.ReasoningBudgetMessage = new(int32(2000)), "stop"
		}, "they are llama.cpp's"),
		Entry("hfRepo", func(s *servicesv1beta1.InferenceModelSpec) { s.HFRepo = "a/b" }, "they are llama.cpp's"),
		Entry("mmproj", func(s *servicesv1beta1.InferenceModelSpec) { s.MMProj = "a.gguf" }, "they are llama.cpp's"),
		Entry("imageMinTokens", func(s *servicesv1beta1.InferenceModelSpec) { s.ImageMinTokens = 1 }, "they are llama.cpp's"),
		Entry("specType", func(s *servicesv1beta1.InferenceModelSpec) { s.SpecType = "draft-mtp" }, "they are llama.cpp's"),
		Entry("batchSize", func(s *servicesv1beta1.InferenceModelSpec) { s.BatchSize = 1 }, "they are llama.cpp's"),
		Entry("ubatchSize", func(s *servicesv1beta1.InferenceModelSpec) { s.UBatchSize = 1 }, "they are llama.cpp's"),
		Entry("threadsBatch", func(s *servicesv1beta1.InferenceModelSpec) { s.ThreadsBatch = 1 }, "they are llama.cpp's"),
		Entry("extraArgs", func(s *servicesv1beta1.InferenceModelSpec) { s.ExtraArgs = []string{"--jinja"} }, "they are llama.cpp's"),
	)

	It("admits requests at once, MTP, 48 Gi and a thinking budget", func() {
		_, m := model()
		m.Name = "tuned-strata"
		m.Spec.Parallel, m.Spec.HostMemoryMiB, m.Spec.ReasoningBudget = 2, 49152, new(int32(2000))
		m.Spec.Strata.MTP, m.Spec.Strata.Prefill, m.Spec.Strata.ConversationCacheMiB = true, 2048, 3072
		Expect(k8sClient.Create(ctx, &m)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &m)).To(Succeed())
	})

	It("admits the sample, once a card is free", func() {
		svc, m := model()
		Expect(k8sClient.Create(ctx, &m)).To(Succeed())
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "strata-card", Labels: map[string]string{"hearthrack.com/service-class": "LOW"}}}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		defer func() { Expect(k8sClient.Delete(ctx, node)).To(Succeed()) }()
		Expect(k8sClient.Create(ctx, &svc)).To(MatchError(ContainSubstring("no node of service class LOW has a card")))
		node.Status.Allocatable = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
		Expect(k8sClient.Status().Update(ctx, node)).To(Succeed())
		Eventually(func() error { return k8sClient.Create(ctx, &svc) }).Should(Succeed())
	})
})
