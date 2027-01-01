package services

import (
	"context"
	"errors"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// observingProvisioner is a Ready fakeProvisioner that can say how loaded it is.
type observingProvisioner struct {
	*fakeProvisioner
	metrics *servicesv1beta1.ServiceMetrics
	err     error
	calls   int
}

func (o *observingProvisioner) Observe(context.Context, *servicesv1beta1.HearthService) (*servicesv1beta1.ServiceMetrics, error) {
	o.calls++
	if o.metrics == nil {
		return nil, o.err
	}
	m := o.metrics.DeepCopy()
	m.ObservedAt = metav1.Now()
	return m, o.err
}

var _ = Describe("HearthService load (status.metrics)", func() {
	const name = "metrics-svc"
	const ns = "default"
	key := types.NamespacedName{Name: name, Namespace: ns}
	ctx := context.Background()
	req := reconcile.Request{NamespacedName: key}

	var obs *observingProvisioner

	BeforeEach(func() {
		readGap = 0
		DeferCleanup(func() { readGap = metricsRequeue })
		obs = &observingProvisioner{
			fakeProvisioner: &fakeProvisioner{
				result:  provider.Result{Ready: true, Reason: "Provisioned", Message: "Serving"},
				binding: provider.Binding{Endpoint: "http://metrics-svc.default.svc:8080"},
			},
			metrics: &servicesv1beta1.ServiceMetrics{GPUUtilPercent: new(int32(99)), Queued: new(int32(0))},
		}
		Expect(k8sClient.Create(ctx, &servicesv1beta1.HearthService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       servicesv1beta1.HearthServiceSpec{Type: "fake", DeletionPolicy: "Retain"},
		})).To(Succeed())
	})

	AfterEach(func() {
		fresh := &servicesv1beta1.HearthService{}
		if err := k8sClient.Get(ctx, key, fresh); err == nil {
			fresh.Finalizers = nil
			_ = k8sClient.Update(ctx, fresh)
			_ = k8sClient.Delete(ctx, fresh)
		}
		_ = k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}})
	})

	reconcileOnce := func() reconcile.Result {
		r := &HearthServiceReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(),
			Recorder: record.NewFakeRecorder(100), Registry: provider.NewRegistry(obs)}
		res, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	get := func() *servicesv1beta1.HearthService {
		svc := &servicesv1beta1.HearthService{}
		Expect(k8sClient.Get(ctx, key, svc)).To(Succeed())
		return svc
	}

	It("publishes the load of a Ready instance and looks again within a minute", func() {
		reconcileOnce() // the finalizer
		res := reconcileOnce()

		svc := get()
		Expect(svc.Status.Metrics).NotTo(BeNil())
		Expect(*svc.Status.Metrics.GPUUtilPercent).To(BeEquivalentTo(99))
		Expect(svc.Status.Metrics.ObservedAt.IsZero()).To(BeFalse())
		Expect(meta.IsStatusConditionTrue(svc.Status.Conditions, conditionMetrics)).To(BeTrue())
		Expect(meta.IsStatusConditionTrue(svc.Status.Conditions, "Ready")).To(BeTrue())
		Expect(res.RequeueAfter).To(Equal(metricsRequeue))
		Expect(res.RequeueAfter).To(BeNumerically("<", readyRequeue))
	})

	It("writes nothing again while the figures hold, and again when one moves", func() {
		reconcileOnce()
		reconcileOnce()
		first := get().Status.Metrics.ObservedAt
		time.Sleep(1100 * time.Millisecond) // metav1.Time is whole seconds

		reconcileOnce()
		Expect(get().Status.Metrics.ObservedAt.Equal(&first)).To(BeTrue(), "the same figures were written again")

		obs.metrics.Queued = new(int32(3))
		reconcileOnce()
		svc := get()
		Expect(*svc.Status.Metrics.Queued).To(BeEquivalentTo(3))
		Expect(svc.Status.Metrics.ObservedAt.After(first.Time)).To(BeTrue())
	})

	It("does not read again at once when its own write wakes it, however the gauge moves", func() {
		readGap = metricsRequeue
		reconcileOnce() // the finalizer
		reconcileOnce()
		before := obs.calls
		obs.metrics.GPUUtilPercent = new(int32(0))
		res := reconcileOnce()
		Expect(obs.calls).To(Equal(before), "a moving gauge was read again within the gap")
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(res.RequeueAfter).To(BeNumerically("<=", metricsRequeue))
	})

	It("keeps Ready when the engine cannot be read, leaves the figures to age, and leaks no key", func() {
		reconcileOnce()
		reconcileOnce()
		seen := get().Status.Metrics.ObservedAt

		obs.metrics, obs.err = nil, errors.New("reading Strata /metrics: answered 401")
		res := reconcileOnce()

		svc := get()
		Expect(meta.IsStatusConditionTrue(svc.Status.Conditions, "Ready")).To(BeTrue())
		Expect(svc.Status.Metrics).NotTo(BeNil())
		Expect(svc.Status.Metrics.ObservedAt.Equal(&seen)).To(BeTrue(), "unread figures must keep their own time")
		c := meta.FindStatusCondition(svc.Status.Conditions, conditionMetrics)
		Expect(c).NotTo(BeNil())
		Expect(c.Status).To(Equal(metav1.ConditionFalse))
		Expect(c.Reason).To(Equal(reasonMetricsUnread))
		Expect(strings.Contains(c.Message, "401")).To(BeTrue())
		Expect(res.RequeueAfter).To(Equal(metricsRequeue))
	})

	It("reads nothing, and does not requeue early, for an instance with nothing to read", func() {
		obs.metrics = nil
		reconcileOnce()
		res := reconcileOnce()

		svc := get()
		Expect(svc.Status.Metrics).To(BeNil())
		Expect(meta.FindStatusCondition(svc.Status.Conditions, conditionMetrics)).To(BeNil())
		Expect(res.RequeueAfter).To(Equal(readyRequeue))
	})
})
