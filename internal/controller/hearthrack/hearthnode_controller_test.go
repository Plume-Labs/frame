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
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

var _ = Describe("HearthNode Controller", func() {
	const name = "test-hearthnode"
	const ns = "default"
	key := types.NamespacedName{Name: name, Namespace: ns}
	ctx := context.Background()

	fn := &hearthrackv1beta1.HearthNode{}

	BeforeEach(func() {
		*fn = hearthrackv1beta1.HearthNode{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthNodeSpec{
				IP: "10.0.0.1", Role: "worker",
				Rack: "rack1", Zone: "zone-a", ServiceClass: "HIGH",
				Network: hearthrackv1beta1.NetworkSpec{
					Address: "10.0.0.1/24",
					Gateway: "10.0.0.1",
					DNS:     []string{"1.1.1.1"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, fn)).To(Succeed())
	})

	AfterEach(func() {
		fresh := &hearthrackv1beta1.HearthNode{}
		if err := k8sClient.Get(ctx, key, fresh); err == nil {
			fresh.Finalizers = nil
			_ = k8sClient.Update(ctx, fresh)
			_ = k8sClient.Delete(ctx, fresh)
		}
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, key, &hearthrackv1beta1.HearthNode{}))
		}, "5s").Should(BeTrue())
	})

	r := func() *HearthNodeReconciler {
		return &HearthNodeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(100)}
	}
	req := reconcile.Request{NamespacedName: key}

	It("adds finalizer on first reconcile", func() {
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, key, fn)).To(Succeed())
		Expect(controllerutil.ContainsFinalizer(fn, hearthNodeFinalizer)).To(BeTrue())
	})

	// HearthNode no longer provisions anything (the Talos path is gone), so a
	// HearthNode whose node is absent waits for it, and says so, rather than
	// dialling a machine.
	It("sets phase=AwaitingNode when k8s Node does not exist", func() {
		_, _ = r().Reconcile(ctx, req) // add finalizer
		res, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(30*time.Second), "polls as a backstop to the Node watch")

		Expect(k8sClient.Get(ctx, key, fn)).To(Succeed())
		Expect(nodePhaseFromStatus(fn)).To(Equal("AwaitingNode"), "part of the Ready.reason contract (docs/crd-reference.md)")
	})

	It("sets Ready=False condition while awaiting the node", func() {
		_, _ = r().Reconcile(ctx, req)
		_, _ = r().Reconcile(ctx, req)

		Expect(k8sClient.Get(ctx, key, fn)).To(Succeed())
		var readyCond *metav1.Condition
		for i := range fn.Status.Conditions {
			if fn.Status.Conditions[i].Type == "Ready" {
				readyCond = &fn.Status.Conditions[i]
			}
		}
		Expect(readyCond).NotTo(BeNil())
		Expect(readyCond.Status).To(Equal(metav1.ConditionFalse))
		Expect(readyCond.Reason).To(Equal("AwaitingNode"))
	})

	// The defect this closes, measured on the live cluster on 2026-09-12: three
	// HearthNode objects 48 days old, all with no spec.disk, all stopped at
	// Discovered -- and not one node carrying hearthrack.com/service-class,
	// while the inference provider uses exactly that label as the nodeSelector
	// of every Deployment it creates. Label projection lived only at the end of
	// the provisioning path, so an unprovisioned HearthNode never reached it.
	//
	// This goes through Reconcile rather than calling reconcileOnline directly.
	// That distinction is the whole test: the existing projection test calls
	// reconcileOnline, which is why it passed for 48 days while nothing in the
	// cluster could reach that function.
	It("projects labels onto an existing node even when the HearthNode was never provisioned", func() {
		ctx := context.Background()

		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "unprovisioned-node"}}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, node) })

		fn := &hearthrackv1beta1.HearthNode{
			ObjectMeta: metav1.ObjectMeta{Name: "unprovisioned", Namespace: "default"},
			Spec: hearthrackv1beta1.HearthNodeSpec{
				IP:           "127.0.0.1",
				Hostname:     "unprovisioned-node",
				Role:         "worker",
				Rack:         "rack-09",
				ServiceClass: "HIGH",
				// Never provisioned by Hearthrack, which is true of every node in
				// this estate.
			},
		}
		Expect(k8sClient.Create(ctx, fn)).To(Succeed())
		DeferCleanup(func() {
			fresh := &hearthrackv1beta1.HearthNode{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: "unprovisioned", Namespace: "default"}, fresh); err == nil {
				fresh.Finalizers = nil
				_ = k8sClient.Update(ctx, fresh)
				_ = k8sClient.Delete(ctx, fresh)
			}
		})

		reconciler := &HearthNodeReconciler{
			Client:   k8sClient,
			Scheme:   k8sClient.Scheme(),
			Recorder: record.NewFakeRecorder(20),
		}
		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "unprovisioned", Namespace: "default"}}
		// The first pass only adds the finalizer and returns.
		_, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		fetched := &corev1.Node{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "unprovisioned-node"}, fetched)).To(Succeed())
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelServiceClass, "HIGH"),
			"the label the inference provider selects on")
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelRack, "rack-09"))
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelRole, "worker"))

		// And it must not report waiting for a node that is there.
		updated := &hearthrackv1beta1.HearthNode{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "unprovisioned", Namespace: "default"}, updated)).To(Succeed())
		Expect(nodePhaseFromStatus(updated)).NotTo(Equal(nodePhaseAwaitingNode),
			"a node that is in the cluster is not awaited")
	})

	// The escalation the classification guards close. A principal bound to
	// hearthnode-editor-role has no RBAC on Node objects at all; without these
	// guards it could create a bare HearthNode named after a classified node
	// and have applyNodeLabel strip every Hearthrack label off it -- service-class
	// included, which is the key the inference provider selects on -- with no
	// admission rejection and nothing in the node's own audit trail.
	It("refuses to strip a node's labels for a HearthNode that classifies nothing", func() {
		ctx := context.Background()

		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: "already-classified-node",
				Labels: map[string]string{
					nodeLabelServiceClass: "HIGH",
					nodeLabelRack:         "rack-01",
				},
			},
		}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, node) })

		// Every classification field empty: this object has nothing to say.
		fn := &hearthrackv1beta1.HearthNode{
			ObjectMeta: metav1.ObjectMeta{Name: "empty-claimant", Namespace: "default"},
			Spec:       hearthrackv1beta1.HearthNodeSpec{IP: "127.0.0.1", Hostname: "already-classified-node"},
		}
		Expect(k8sClient.Create(ctx, fn)).To(Succeed())
		DeferCleanup(func() {
			fresh := &hearthrackv1beta1.HearthNode{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: "empty-claimant", Namespace: "default"}, fresh); err == nil {
				fresh.Finalizers = nil
				_ = k8sClient.Update(ctx, fresh)
				_ = k8sClient.Delete(ctx, fresh)
			}
		})

		reconciler := &HearthNodeReconciler{
			Client:   k8sClient,
			Scheme:   k8sClient.Scheme(),
			Recorder: record.NewFakeRecorder(20),
		}
		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "empty-claimant", Namespace: "default"}}
		_, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		fetched := &corev1.Node{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "already-classified-node"}, fetched)).To(Succeed())
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelServiceClass, "HIGH"),
			"an object with nothing to project must not unclassify a node")
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelRack, "rack-01"))

		updated := &hearthrackv1beta1.HearthNode{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "empty-claimant", Namespace: "default"}, updated)).To(Succeed())
		Expect(nodePhaseFromStatus(updated)).To(Equal(nodePhaseUnclassified))
	})

	It("refuses a second HearthNode claiming a node another one already classifies", func() {
		ctx := context.Background()

		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "contested-node"}}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, node) })

		mk := func(name, class string) *hearthrackv1beta1.HearthNode {
			fn := &hearthrackv1beta1.HearthNode{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				Spec: hearthrackv1beta1.HearthNodeSpec{
					IP: "127.0.0.1", Hostname: "contested-node", Role: "worker",
					ServiceClass: hearthrackv1beta1.ServiceClass(class),
				},
			}
			Expect(k8sClient.Create(ctx, fn)).To(Succeed())
			DeferCleanup(func() {
				fresh := &hearthrackv1beta1.HearthNode{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: "default"}, fresh); err == nil {
					fresh.Finalizers = nil
					_ = k8sClient.Update(ctx, fresh)
					_ = k8sClient.Delete(ctx, fresh)
				}
			})
			return fn
		}

		first := mk("owner", "HIGH")
		// A distinct creation timestamp is what decides which object owns the
		// node, and envtest's clock has second granularity.
		time.Sleep(1100 * time.Millisecond)
		second := mk("usurper", "LOW")

		reconciler := &HearthNodeReconciler{
			Client:   k8sClient,
			Scheme:   k8sClient.Scheme(),
			Recorder: record.NewFakeRecorder(20),
		}
		for _, fn := range []*hearthrackv1beta1.HearthNode{first, second} {
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: fn.Name, Namespace: "default"}}
			_, err := reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			_, err = reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
		}

		fetched := &corev1.Node{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "contested-node"}, fetched)).To(Succeed())
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelServiceClass, "HIGH"),
			"the node keeps answering to the object that claimed it first")

		usurper := &hearthrackv1beta1.HearthNode{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "usurper", Namespace: "default"}, usurper)).To(Succeed())
		Expect(nodePhaseFromStatus(usurper)).To(Equal(nodePhaseUnclassified))
	})

	It("projects the hearthrack-prefixed rack label and skips empty values", func() {
		ctx := context.Background()

		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "label-projection-node",
				Labels: map[string]string{"topology.kubernetes.io/rack": "stale"},
			},
		}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, node) })

		fn := &hearthrackv1beta1.HearthNode{
			ObjectMeta: metav1.ObjectMeta{Name: "label-projection", Namespace: "default"},
			Spec: hearthrackv1beta1.HearthNodeSpec{
				IP:           "127.0.0.1",
				Role:         "worker",
				Hostname:     "label-projection-node",
				Rack:         "rack-07",
				ServiceClass: "HIGH",
				// Zone and RDMAInterface deliberately left empty.
			},
		}
		Expect(k8sClient.Create(ctx, fn)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, fn) })

		reconciler := &HearthNodeReconciler{
			Client:   k8sClient,
			Scheme:   k8sClient.Scheme(),
			Recorder: record.NewFakeRecorder(20),
		}
		_, err := reconciler.reconcileOnline(ctx, fn)
		Expect(err).NotTo(HaveOccurred())

		fetched := &corev1.Node{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "label-projection-node"}, fetched)).To(Succeed())
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelRack, "rack-07"))
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelServiceClass, "HIGH"))
		Expect(fetched.Labels).To(HaveKeyWithValue(nodeLabelRole, "worker"))
		Expect(fetched.Labels).NotTo(HaveKey(nodeLabelZone), "an empty zone must not be written")
		Expect(fetched.Labels).NotTo(HaveKey(nodeLabelRDMA), "no RDMA interface, no label")
		Expect(fetched.Labels).NotTo(HaveKey("topology.kubernetes.io/rack"),
			"the reserved-prefix key must be cleaned up on reconcile")
	})

	// Deleting a HearthNode is what an operator does to stop classifying a
	// node, and the finalizer is the only thing that takes the labels back.
	// Every label the write path projects must go, service-class first: it is
	// the one the inference provider selects on, and a leftover keeps
	// workloads landing on a node nobody classifies any more. Labels Hearthrack
	// does not own stay.
	It("strips every projected label from the node when the HearthNode is deleted", func() {
		ctx := context.Background()

		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
			Name:   "declassified-node",
			Labels: map[string]string{"kubernetes.io/hostname": "declassified-node"},
		}}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, node) })

		fn := &hearthrackv1beta1.HearthNode{
			ObjectMeta: metav1.ObjectMeta{Name: "declassified", Namespace: "default"},
			Spec: hearthrackv1beta1.HearthNodeSpec{
				IP: "127.0.0.1", Hostname: "declassified-node", Role: "worker",
				Rack: "rack-03", Zone: "zone-b", ServiceClass: "HIGH", RDMAInterface: "ib0",
			},
		}
		Expect(k8sClient.Create(ctx, fn)).To(Succeed())
		key := types.NamespacedName{Name: "declassified", Namespace: "default"}
		DeferCleanup(func() {
			fresh := &hearthrackv1beta1.HearthNode{}
			if err := k8sClient.Get(ctx, key, fresh); err == nil {
				fresh.Finalizers = nil
				_ = k8sClient.Update(ctx, fresh)
				_ = k8sClient.Delete(ctx, fresh)
			}
		})

		reconciler := &HearthNodeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(20)}
		req := reconcile.Request{NamespacedName: key}
		for range 2 { // finalizer, then projection
			_, err := reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
		}
		fetched := &corev1.Node{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "declassified-node"}, fetched)).To(Succeed())
		for _, k := range hearthNodeLabels {
			Expect(fetched.Labels).To(HaveKey(k), "precondition: %s projected", k)
		}

		Expect(k8sClient.Delete(ctx, fn)).To(Succeed())
		_, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "declassified-node"}, fetched)).To(Succeed())
		// Literal keys, not hearthNodeLabels: a key dropped from that list must
		// fail here, not vanish from both sides of the assertion.
		for _, k := range []string{
			"hearthrack.com/service-class", "hearthrack.com/role", "hearthrack.com/rack",
			"hearthrack.com/rdma", "topology.kubernetes.io/zone",
		} {
			Expect(fetched.Labels).NotTo(HaveKey(k), "the finalizer must take %s back", k)
		}
		Expect(fetched.Labels).To(HaveKeyWithValue("kubernetes.io/hostname", "declassified-node"),
			"labels Hearthrack does not own stay")
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, key, &hearthrackv1beta1.HearthNode{}))
		}, "5s").Should(BeTrue(), "the finalizer is released")
	})
})
