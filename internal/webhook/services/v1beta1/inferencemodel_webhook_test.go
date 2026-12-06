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
