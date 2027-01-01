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
	"maps"
	"strconv"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

func ntWithNode(ns hearthrackv1beta1.NodeTuningNodeStatus) *hearthrackv1beta1.NodeTuning {
	return &hearthrackv1beta1.NodeTuning{
		ObjectMeta: metav1.ObjectMeta{Name: "a", Generation: 3},
		Status:     hearthrackv1beta1.NodeTuningStatus{Nodes: []hearthrackv1beta1.NodeTuningNodeStatus{ns}},
	}
}

// The filter's whole contract: an update that cannot change what Reconcile
// decides is dropped, and one that can is never dropped.
func TestNodeTuningInputsChanged(t *testing.T) {
	restarted := metav1.NewTime(time.Unix(1_700_000_000, 0))
	base := hearthrackv1beta1.NodeTuningNodeStatus{
		Name:                "node-1",
		Phase:               hearthrackv1beta1.PhaseDrifted,
		Observed:            hearthrackv1beta1.ObservedTuning{TunedProfile: "x", KSM: &hearthrackv1beta1.ObservedKSM{MemoryKSM: false, PagesSharing: 1}},
		RestartedAt:         &restarted,
		RestartedGeneration: 3,
	}
	cases := []struct {
		name   string
		mutate func(*hearthrackv1beta1.NodeTuning)
		want   bool
	}{
		{"agent tick moving only the KSM counters", func(nt *hearthrackv1beta1.NodeTuning) {
			nt.Status.Nodes[0].Observed.KSM.PagesSharing = 99
			nt.Status.Nodes[0].Observed.KSM.GeneralProfit = 42
		}, false},
		{"controller writing its own phase, message and realization", func(nt *hearthrackv1beta1.NodeTuning) {
			nt.Status.Nodes[0].Phase = hearthrackv1beta1.PhaseInSync
			nt.Status.Nodes[0].Message = "m"
			nt.Status.Nodes[0].Realization = hearthrackv1beta1.RealizationEffective
			nt.Status.ObservedGeneration = 3
		}, false},
		{"KSM observed enabled", func(nt *hearthrackv1beta1.NodeTuning) { nt.Status.Nodes[0].Observed.KSM.MemoryKSM = true }, true},
		// nil and {memoryKSM:false} are the same input to diffTuning.
		{"KSM block dropped while disabled", func(nt *hearthrackv1beta1.NodeTuning) {
			nt.Status.Nodes[0].Observed.KSM = nil
		}, false},
		{"tuned profile observed", func(nt *hearthrackv1beta1.NodeTuning) { nt.Status.Nodes[0].Observed.TunedProfile = "y" }, true},
		{"restart record cleared by a human", func(nt *hearthrackv1beta1.NodeTuning) { nt.Status.Nodes[0].RestartedAt = nil }, true},
		{"restart generation moved", func(nt *hearthrackv1beta1.NodeTuning) { nt.Status.Nodes[0].RestartedGeneration = 4 }, true},
		{"spec edited", func(nt *hearthrackv1beta1.NodeTuning) { nt.Generation = 4 }, true},
		{"deletion requested", func(nt *hearthrackv1beta1.NodeTuning) {
			now := metav1.Now()
			nt.DeletionTimestamp = &now
		}, true},
		{"agent upserting a new node entry", func(nt *hearthrackv1beta1.NodeTuning) {
			nt.Status.Nodes = append(nt.Status.Nodes, hearthrackv1beta1.NodeTuningNodeStatus{Name: "node-2"})
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldNT := ntWithNode(*base.DeepCopy())
			newNT := oldNT.DeepCopy()
			tc.mutate(newNT)
			if got := nodeTuningInputsChanged(event.UpdateEvent{ObjectOld: oldNT, ObjectNew: newNT}); got != tc.want {
				t.Fatalf("nodeTuningInputsChanged = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestNodeInputsChanged(t *testing.T) {
	ready := func(s corev1.ConditionStatus, hb time.Time) []corev1.NodeCondition {
		return []corev1.NodeCondition{{Type: corev1.NodeReady, Status: s, LastHeartbeatTime: metav1.NewTime(hb)}}
	}
	base := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1", Labels: map[string]string{"role": "w"}, Annotations: map[string]string{"k": "v"}},
		Status:     corev1.NodeStatus{Conditions: ready(corev1.ConditionTrue, time.Unix(0, 0))},
	}
	cases := []struct {
		name   string
		mutate func(*corev1.Node)
		want   bool
	}{
		{"kubelet heartbeat", func(n *corev1.Node) {
			n.Status.Conditions = ready(corev1.ConditionTrue, time.Unix(60, 0))
			n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
			n.ResourceVersion = "2"
		}, false},
		{"label", func(n *corev1.Node) { n.Labels["role"] = "x" }, true},
		{"approval or protocol annotation", func(n *corev1.Node) {
			n.Annotations[hearthrackv1beta1.ApprovalAnnotation] = "3"
		}, true},
		{"cordon", func(n *corev1.Node) { n.Spec.Unschedulable = true }, true},
		{"readiness", func(n *corev1.Node) { n.Status.Conditions = ready(corev1.ConditionFalse, time.Unix(60, 0)) }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newNode := base.DeepCopy()
			tc.mutate(newNode)
			if got := nodeInputsChanged(event.UpdateEvent{ObjectOld: base, ObjectNew: newNode}); got != tc.want {
				t.Fatalf("nodeInputsChanged = %t, want %t", got, tc.want)
			}
		})
	}
}

// liveNodeListCounter counts the Node lists served by the APIReader.
type liveNodeListCounter struct {
	client.Reader
	nodeLists int
}

func (c *liveNodeListCounter) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*corev1.NodeList); ok {
		c.nodeLists++
	}
	return c.Reader.List(ctx, list, opts...)
}

// These specs drive a rollout through the event filter as well as through
// Reconcile: every external step the state machine waits on must produce an
// update the filter passes, or a step that produces none must be requeued.
// That is what keeps a filtered controller progressing.
var _ = Describe("NodeTuning event filtering", func() {
	ctx := context.Background()
	worker := map[string]string{"role": "events-worker"}
	var live *liveNodeListCounter

	rec := func() *NodeTuningReconciler {
		return &NodeTuningReconciler{
			Client: k8sClient, APIReader: live, Scheme: k8sClient.Scheme(),
			Recorder: record.NewFakeRecorder(100), DrainTimeout: 30 * time.Second, RestartTimeout: 30 * time.Second,
		}
	}
	reconcileA := func() reconcile.Result {
		res, err := rec().Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "ev-a"}})
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	getNode := func() *corev1.Node {
		n := &corev1.Node{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "ev-node-1"}, n)).To(Succeed())
		return n
	}
	getNT := func() *hearthrackv1beta1.NodeTuning {
		nt := &hearthrackv1beta1.NodeTuning{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "ev-a"}, nt)).To(Succeed())
		return nt
	}
	// nodeStep applies mutate to the node and asserts the filter lets the
	// resulting update through.
	nodeStep := func(what string, status bool, mutate func(*corev1.Node)) {
		before := getNode()
		after := before.DeepCopy()
		mutate(after)
		if status {
			Expect(k8sClient.Status().Update(ctx, after)).To(Succeed())
		} else {
			Expect(k8sClient.Update(ctx, after)).To(Succeed())
		}
		Expect(nodeInputsChanged(event.UpdateEvent{ObjectOld: before, ObjectNew: getNode()})).To(BeTrue(),
			"%s must reach the controller through the Node filter", what)
	}
	observe := func(what string, memoryKSM bool) {
		before := getNT()
		after := before.DeepCopy()
		found := false
		for i := range after.Status.Nodes {
			if after.Status.Nodes[i].Name == "ev-node-1" {
				after.Status.Nodes[i].Observed = hearthrackv1beta1.ObservedTuning{KSM: &hearthrackv1beta1.ObservedKSM{MemoryKSM: memoryKSM}}
				found = true
			}
		}
		if !found {
			after.Status.Nodes = append(after.Status.Nodes, hearthrackv1beta1.NodeTuningNodeStatus{
				Name: "ev-node-1", Observed: hearthrackv1beta1.ObservedTuning{KSM: &hearthrackv1beta1.ObservedKSM{MemoryKSM: memoryKSM}},
			})
		}
		Expect(k8sClient.Status().Update(ctx, after)).To(Succeed())
		Expect(nodeTuningInputsChanged(event.UpdateEvent{ObjectOld: before, ObjectNew: getNT()})).To(BeTrue(),
			"%s must reach the controller through the NodeTuning filter", what)
	}
	annotate := func(kv map[string]string) func(*corev1.Node) {
		return func(n *corev1.Node) {
			if n.Annotations == nil {
				n.Annotations = map[string]string{}
			}
			maps.Copy(n.Annotations, kv)
		}
	}
	phase := func() hearthrackv1beta1.NodeTuningPhase {
		for _, ns := range getNT().Status.Nodes {
			if ns.Name == "ev-node-1" {
				return ns.Phase
			}
		}
		return ""
	}

	BeforeEach(func() {
		live = &liveNodeListCounter{Reader: k8sClient}
		Expect(k8sClient.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "ev-node-1", Labels: worker}})).To(Succeed())
		nodeStep("node becoming Ready", true, func(n *corev1.Node) {
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue,
				LastHeartbeatTime: metav1.Now(), LastTransitionTime: metav1.Now()}}
		})
		Expect(k8sClient.Create(ctx, &hearthrackv1beta1.NodeTuning{
			ObjectMeta: metav1.ObjectMeta{Name: "ev-a"},
			Spec:       hearthrackv1beta1.NodeTuningSpec{NodeSelector: &metav1.LabelSelector{MatchLabels: worker}, KSM: &hearthrackv1beta1.KSMSpec{Enabled: true}},
		})).To(Succeed())
	})

	AfterEach(func() {
		_ = k8sClient.Delete(ctx, &hearthrackv1beta1.NodeTuning{ObjectMeta: metav1.ObjectMeta{Name: "ev-a"}})
		Eventually(func() bool {
			_, _ = rec().Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "ev-a"}})
			return apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: "ev-a"}, &hearthrackv1beta1.NodeTuning{}))
		}, "5s", "50ms").Should(BeTrue())
		_ = k8sClient.Delete(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "ev-node-1"}})
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: "ev-node-1"}, &corev1.Node{}))
		}, "5s").Should(BeTrue())
	})

	It("reads nodes live only on a pass that may write to one", func() {
		observe("the agent reporting KSM already on", true)
		reconcileA()
		Expect(phase()).To(Equal(hearthrackv1beta1.PhaseInSync))
		Expect(live.nodeLists).To(BeZero(), "a pass that only reports must not list every node through the API server")

		observe("the agent reporting KSM off", false)
		nodeStep("the agent publishing its unit", false, annotate(map[string]string{
			hearthrackv1beta1.TuningUnitAnnotation:            "k3s-agent",
			hearthrackv1beta1.TuningUnitActiveEnterAnnotation: time.Now().Add(-time.Hour).Format(time.RFC3339Nano),
		}))
		reconcileA()
		Expect(phase()).To(Equal(hearthrackv1beta1.PhaseRebootPending))
		Expect(live.nodeLists).To(BeZero(), "an unapproved node cannot be cordoned, so its pass stays on the cache")

		nodeStep("the approval", false, annotate(map[string]string{
			hearthrackv1beta1.ApprovalAnnotation: strconv.FormatInt(getNT().Generation, 10),
		}))
		reconcileA()
		Expect(getNode().Spec.Unschedulable).To(BeTrue())
		Expect(live.nodeLists).To(BeNumerically(">", 0), "the pass that cordons must decide on a live node list")
	})

	It("progresses through a whole rollout on filtered events and requeues alone", func() {
		observe("the agent reporting KSM off", false)
		nodeStep("the agent publishing its unit", false, annotate(map[string]string{
			hearthrackv1beta1.TuningUnitAnnotation:            "k3s-agent",
			hearthrackv1beta1.TuningUnitActiveEnterAnnotation: time.Now().Add(-time.Hour).Format(time.RFC3339Nano),
		}))
		nodeStep("the approval", false, annotate(map[string]string{
			hearthrackv1beta1.ApprovalAnnotation: strconv.FormatInt(getNT().Generation, 10),
		}))

		By("cordon and drain: nothing on the node produces an event while waiting, so the pass requeues")
		Expect(reconcileA().RequeueAfter).To(BeNumerically(">", 0))
		Expect(getNode().Spec.Unschedulable).To(BeTrue())
		Expect(reconcileA().RequeueAfter).To(BeNumerically(">", 0))
		Expect(getNode().Annotations).To(HaveKey(hearthrackv1beta1.TuningRestartRequestedAnnotation))

		By("the agent reporting the unit came back")
		nodeStep("the restarted unit's timestamp", false, annotate(map[string]string{
			hearthrackv1beta1.TuningUnitActiveEnterAnnotation: time.Now().Format(time.RFC3339Nano),
		}))
		reconcileA()
		Expect(getNode().Spec.Unschedulable).To(BeFalse())
		Expect(phase()).To(Equal(hearthrackv1beta1.PhaseApplying))

		var restarted *metav1.Time
		for _, ns := range getNT().Status.Nodes {
			if ns.Name == "ev-node-1" {
				restarted = ns.RestartedAt
				Expect(ns.Realization).To(Equal(hearthrackv1beta1.RealizationFullyRealized), "no pods on the node")
			}
		}
		Expect(restarted).NotTo(BeNil())

		By("the agent re-observing after the restart")
		observe("the agent observing KSM on", true)
		reconcileA()
		Expect(phase()).To(Equal(hearthrackv1beta1.PhaseInSync))
	})

	It("keeps polling a node whose pods predate the restart", func() {
		restartAt := metav1.Now()
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "ev-old", Namespace: "default"},
			Spec: corev1.PodSpec{NodeName: "ev-node-1", Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
				RestartPolicy: corev1.RestartPolicyNever},
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0)) })
		old := metav1.NewTime(restartAt.Add(-time.Hour))
		pod.Status.Phase = corev1.PodRunning
		pod.Status.StartTime = &old
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())

		nt := getNT()
		nt.Status.Nodes = []hearthrackv1beta1.NodeTuningNodeStatus{{
			Name: "ev-node-1", RestartedAt: &restartAt,
			Observed: hearthrackv1beta1.ObservedTuning{KSM: &hearthrackv1beta1.ObservedKSM{MemoryKSM: true}},
		}}
		Expect(k8sClient.Status().Update(ctx, nt)).To(Succeed())

		Expect(reconcileA().RequeueAfter).To(BeNumerically(">", 0),
			"Effective is promoted only by a later look at the pods, and nothing else triggers one")

		Expect(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0))).To(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod), &corev1.Pod{}))
		}, "5s").Should(BeTrue())
		Expect(reconcileA().RequeueAfter).To(BeZero(), "a FullyRealized, InSync node needs no polling")
	})
})
