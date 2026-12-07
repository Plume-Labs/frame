package v1beta1

import (
	"context"
	"os"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	framev1beta1 "github.com/Plume-Labs/frame/api/frame/v1beta1"
	servicesv1beta1 "github.com/Plume-Labs/frame/api/services/v1beta1"
)

func TestDeletingAModelSomethingServesIsRefused(t *testing.T) {
	s := runtime.NewScheme()
	if err := servicesv1beta1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	serving := func(name, kind string) *servicesv1beta1.FrameService {
		return &servicesv1beta1.FrameService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop"},
			Spec: servicesv1beta1.FrameServiceSpec{
				Type:       kind,
				Parameters: map[string]framev1beta1.ParameterValue{"model": "served"},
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
			return estimate(&servicesv1beta1.FrameService{
				ObjectMeta: metav1.ObjectMeta{Name: "estimated", Namespace: "default"},
				Spec: servicesv1beta1.FrameServiceSpec{
					Type: "inference", ServiceClass: "HIGH",
					Parameters: map[string]framev1beta1.ParameterValue{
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
		raw, err := os.ReadFile("../../../../config/samples/services_v1beta1_frameservice_adopted.yaml")
		Expect(err).NotTo(HaveOccurred())
		docs := strings.Split(string(raw), "\n---\n")
		var model servicesv1beta1.InferenceModel
		Expect(yaml.UnmarshalStrict([]byte(docs[1]), &model)).To(Succeed())
		Expect(k8sClient.Create(ctx, &model)).To(Succeed())
		var svc servicesv1beta1.FrameService
		Expect(yaml.UnmarshalStrict([]byte(docs[0]), &svc)).To(Succeed())
		svc.Namespace = "default"
		Expect(k8sClient.Create(ctx, &svc)).To(Succeed())
	})
})
