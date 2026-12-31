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
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// reconcileCounter counts NodeTuning Gets by name. Reconcile's first call is
// that Get, through Client; every other NodeTuning read goes through the
// APIReader, which is not wrapped. So the count is the number of reconciles.
type reconcileCounter struct {
	client.Client
	mu     sync.Mutex
	counts map[string]int
}

func (c *reconcileCounter) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*hearthrackv1beta1.NodeTuning); ok {
		c.mu.Lock()
		c.counts[key.Name]++
		c.mu.Unlock()
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *reconcileCounter) count(name string) func() int {
	return func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.counts[name]
	}
}

// The filter specs next door test each predicate on its own. This one checks
// they are wired to the right watch: through SetupWithManager, a running
// manager, and real watch events.
var _ = Describe("NodeTuning controller under a manager", func() {
	It("wakes on what it decides on, and only the objects concerned", func() {
		lbl := map[string]string{"role": "mgr-worker"}
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "mgr-node-1", Labels: lbl}}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		heartbeat := func(at time.Time) {
			n := &corev1.Node{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: node.Name}, n)).To(Succeed())
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue,
				LastHeartbeatTime: metav1.NewTime(at), LastTransitionTime: metav1.NewTime(time.Unix(0, 0))}}
			Expect(k8sClient.Status().Update(ctx, n)).To(Succeed())
		}
		heartbeat(time.Now())

		// No restart-gated field: nothing here requeues, so every reconcile
		// counted below came from a watch event.
		newNT := func(name string, sel map[string]string) {
			Expect(k8sClient.Create(ctx, &hearthrackv1beta1.NodeTuning{
				ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: hearthrackv1beta1.NodeTuningSpec{
					NodeSelector: &metav1.LabelSelector{MatchLabels: sel},
					TunedProfile: "p",
				},
			})).To(Succeed())
		}
		newNT("mgr-a", lbl)
		newNT("mgr-b", map[string]string{"role": "mgr-nothing"})
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, &hearthrackv1beta1.NodeTuning{ObjectMeta: metav1.ObjectMeta{Name: "mgr-a"}})
			_ = k8sClient.Delete(ctx, &hearthrackv1beta1.NodeTuning{ObjectMeta: metav1.ObjectMeta{Name: "mgr-b"}})
			_ = k8sClient.Delete(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node.Name}})
		})

		// The agent's write on "a": an observed value Reconcile reads.
		agentWrites := func(mutate func(*hearthrackv1beta1.ObservedTuning)) {
			Eventually(func() error {
				nt := &hearthrackv1beta1.NodeTuning{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: "mgr-a"}, nt); err != nil {
					return err
				}
				found := false
				for i := range nt.Status.Nodes {
					if nt.Status.Nodes[i].Name == node.Name {
						mutate(&nt.Status.Nodes[i].Observed)
						found = true
					}
				}
				if !found {
					ns := hearthrackv1beta1.NodeTuningNodeStatus{Name: node.Name}
					mutate(&ns.Observed)
					nt.Status.Nodes = append(nt.Status.Nodes, ns)
				}
				return k8sClient.Status().Update(ctx, nt)
			}, "5s", "50ms").Should(Succeed())
		}
		agentWrites(func(o *hearthrackv1beta1.ObservedTuning) {
			o.TunedProfile = "p"
			o.KSM = &hearthrackv1beta1.ObservedKSM{PagesSharing: 1}
		})

		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:     scheme.Scheme,
			Metrics:    metricsserver.Options{BindAddress: "0"},
			Controller: config.Controller{SkipNameValidation: new(true)},
		})
		Expect(err).NotTo(HaveOccurred())
		counter := &reconcileCounter{Client: mgr.GetClient(), counts: map[string]int{}}
		Expect((&NodeTuningReconciler{
			Client: counter, APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(),
			Recorder: record.NewFakeRecorder(100),
		}).SetupWithManager(mgr)).To(Succeed())

		mctx, mcancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer GinkgoRecover()
			defer wg.Done()
			Expect(mgr.Start(mctx)).To(Succeed())
		}()
		DeferCleanup(func() { mcancel(); wg.Wait() })

		a, b := counter.count("mgr-a"), counter.count("mgr-b")
		// settled waits until neither object is being reconciled any more and
		// returns both counts.
		settled := func() (int, int) {
			var na, nb int
			Eventually(func() bool {
				na, nb = a(), b()
				time.Sleep(time.Second)
				return na > 0 && nb > 0 && a() == na && b() == nb
			}, "15s", "10ms").Should(BeTrue())
			return na, nb
		}
		// quiet asserts act wakes neither object, counting from a settled state.
		quiet := func(what string, act func()) {
			na, nb := settled()
			act()
			Consistently(func() []int { return []int{a(), b()} }, "2s", "100ms").Should(Equal([]int{na, nb}),
				"%s must not wake any NodeTuning", what)
		}

		By("noise: an agent tick moving only counters, a kubelet heartbeat")
		quiet("a counter-only status write", func() {
			agentWrites(func(o *hearthrackv1beta1.ObservedTuning) { o.KSM.PagesSharing = 2 })
		})
		quiet("a kubelet heartbeat", func() { heartbeat(time.Now().Add(time.Minute)) })

		By("an input in a's own status wakes a, not its sibling")
		na, nb := settled()
		agentWrites(func(o *hearthrackv1beta1.ObservedTuning) { o.TunedProfile = "q" })
		Eventually(a, "10s", "50ms").Should(BeNumerically(">", na))
		Consistently(b, "2s", "100ms").Should(Equal(nb), "a sibling's status write must not wake b")

		By("a sibling's spec edit wakes both")
		na, nb = settled()
		Eventually(func() error {
			nt := &hearthrackv1beta1.NodeTuning{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: "mgr-b"}, nt); err != nil {
				return err
			}
			nt.Spec.TunedProfile = "r"
			return k8sClient.Update(ctx, nt)
		}, "5s", "50ms").Should(Succeed())
		Eventually(a, "10s", "50ms").Should(BeNumerically(">", na))
		Eventually(b, "10s", "50ms").Should(BeNumerically(">", nb))

		By("a node label change wakes both")
		na, nb = settled()
		Eventually(func() error {
			n := &corev1.Node{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: node.Name}, n); err != nil {
				return err
			}
			n.Labels["zone"] = "z"
			return k8sClient.Update(ctx, n)
		}, "5s", "50ms").Should(Succeed())
		Eventually(a, "10s", "50ms").Should(BeNumerically(">", na))
		Eventually(b, "10s", "50ms").Should(BeNumerically(">", nb))
	})
})
