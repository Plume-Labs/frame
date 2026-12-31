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
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

const hearthNodeFinalizer = "hearthrack.com/hearthnode"

// HearthNode lifecycle phases.
const (
	// nodePhaseAwaitingNode means no Kubernetes Node carries the name this
	// HearthNode classifies. HearthNode does not install machines —
	// HearthInstall does — so there is nothing to do but wait for the node to
	// join; the Node watch wakes the reconciler when it does.
	nodePhaseAwaitingNode = "AwaitingNode"
	// nodePhaseOnline means the corresponding Kubernetes Node is Ready.
	nodePhaseOnline = "Online"
	// nodePhaseDegraded means the corresponding Kubernetes Node reports
	// Ready=False.
	nodePhaseDegraded = "Degraded"
)

// nodePhaseFromStatus is the HearthNode reconciler's state-machine input.
//
// The Ready condition's reason carries the phase.
func nodePhaseFromStatus(fn *hearthrackv1beta1.HearthNode) string {
	return readyReason(fn.Status.Conditions)
}

// HearthNodeReconciler reconciles a HearthNode object
type HearthNodeReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthnodes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthnodes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthnodes/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch;patch;update

func (r *HearthNodeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var fn hearthrackv1beta1.HearthNode
	if err := r.Get(ctx, req.NamespacedName, &fn); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !fn.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &fn)
	}

	if !controllerutil.ContainsFinalizer(&fn, hearthNodeFinalizer) {
		controllerutil.AddFinalizer(&fn, hearthNodeFinalizer)
		return ctrl.Result{}, r.Update(ctx, &fn)
	}

	// Classification comes first, and it does not depend on provisioning.
	//
	// Role, rack, zone, service class and RDMA are facts about a machine that
	// hold however the machine was installed, and they are what the inference
	// provider, the scheduler and the placement screen read. So if the node
	// this object describes is in the cluster, its labels get projected --
	// whatever phase the HearthNode is in, and whether or not Hearthrack ever
	// installed it.
	//
	// Before this, projection lived only at the end of the provisioning path.
	// Measured on the live cluster on 2026-09-12: three HearthNode objects 48
	// days old, none with spec.disk, all stopped at Discovered, and not one
	// node carrying hearthrack.com/service-class -- which
	// internal/services/provider/inference/inference.go uses as the
	// nodeSelector of every Deployment it creates. Nothing had been scheduled
	// through it only because the estate's one HearthService was blocked a step
	// earlier on a PVC that does not exist.
	nodeName := fn.Spec.Hostname
	if nodeName == "" {
		nodeName = fn.Name
	}
	var node corev1.Node
	switch err := r.Get(ctx, types.NamespacedName{Name: nodeName}, &node); {
	case err == nil:
		if reason, msg, ok := r.mayClassify(ctx, &fn, nodeName); !ok {
			return ctrl.Result{}, r.setPhase(ctx, &fn, reason, msg)
		}
		return r.reconcileOnline(ctx, &fn)
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, err
	}

	// No node of that name is in the cluster. This used to fall through to a
	// provisioning path that dialled a Talos maintenance API; that path is
	// gone, and HearthNode only classifies.
	return r.awaitNode(ctx, &fn, nodeName)
}

// awaitNode records that the node this HearthNode classifies is not in the
// cluster, and polls as a backstop to the Node watch.
func (r *HearthNodeReconciler) awaitNode(ctx context.Context, fn *hearthrackv1beta1.HearthNode, nodeName string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("Node not in the cluster", "nodeName", nodeName)
	r.Recorder.Event(fn, corev1.EventTypeWarning, "NodeNotFound", "Waiting for node "+nodeName+" to join the cluster")
	return ctrl.Result{RequeueAfter: 30 * time.Second},
		r.setPhase(ctx, fn, nodePhaseAwaitingNode, "No Kubernetes Node named "+nodeName+"; waiting for it to join the cluster")
}

// The labels Hearthrack projects from a HearthNode onto its corev1.Node. These are
// API, not an implementation detail: the inference provider's NodeSelector
// and the HearthJob controller's Workflow labels both read
// nodeLabelServiceClass, so renaming one of these silently unschedules
// everything that selects on it (F12).
//
// rack is under hearthrack.com, not topology.kubernetes.io: the
// well-known keys in the kubernetes.io namespace are zone and region, and
// rack is not one of them — that prefix is reserved for upstream.
//
// A caution for anyone reading nodeLabelServiceClass and generalising: the
// same key means something else on a Namespace, where
// HearthResourceQuota uses it to select which namespaces a quota projects
// into. Two meanings, one key, distinguished only by what it is attached to.
const (
	nodeLabelRack         = "hearthrack.com/rack"
	nodeLabelZone         = "topology.kubernetes.io/zone"
	nodeLabelServiceClass = "hearthrack.com/service-class"
	nodeLabelRole         = "hearthrack.com/role"
	nodeLabelRDMA         = "hearthrack.com/rdma"

	// nodePhaseUnclassified is the state of a HearthNode that names a real node
	// but is not allowed to write labels onto it. See mayClassify.
	nodePhaseUnclassified = "Unclassified"
)

// hearthNodeLabels is every key reconcileDelete strips. Keeping the list in
// one place is what stops a fifth label being added to the write path and
// forgotten in the delete path.
var hearthNodeLabels = []string{
	nodeLabelRack, nodeLabelZone, nodeLabelServiceClass, nodeLabelRole, nodeLabelRDMA,
}

// applyNodeLabel sets key when value is non-empty and removes it otherwise.
// Writing an empty value is legal but makes "unclassified" and "explicitly
// empty" indistinguishable to a selector, which is not a distinction Hearthrack
// wants to have to explain.
func applyNodeLabel(labels map[string]string, key, value string) {
	if value == "" {
		delete(labels, key)
		return
	}
	labels[key] = value
}

// mayClassify decides whether this HearthNode is allowed to write labels onto
// the node it names. It exists because matching is by name and nothing proves
// a HearthNode has anything to do with the node it claims.
//
// That was already true of reconcileOnline, but reaching it used to cost a
// provisioning attempt and two reconciles. Projecting before any of that --
// which is the point of the change this guard ships with -- made a latent
// escalation immediate: a principal bound to hearthnode-editor-role has
// no RBAC on Node objects at all, and could otherwise create a bare HearthNode
// named after a classified node and have applyNodeLabel strip every Hearthrack
// label off it, service-class included, on the next reconcile.
//
// Returns a condition reason, a message, and whether projection may proceed.
func (r *HearthNodeReconciler) mayClassify(ctx context.Context, fn *hearthrackv1beta1.HearthNode, nodeName string) (string, string, bool) {
	// An object that classifies nothing has nothing to say about a node, and
	// must not be able to say it by deleting what is there. This is the shape
	// the escalation takes: every field empty, so every label removed.
	if fn.Spec.Rack == "" && fn.Spec.Zone == "" && fn.Spec.Role == "" &&
		string(fn.Spec.ServiceClass) == "" && fn.Spec.RDMAInterface == "" {
		return nodePhaseUnclassified,
			"No classification to project; refusing to strip labels from node " + nodeName, false
	}

	// Two HearthNodes naming one node is a contradiction whoever wrote them
	// second. Refusing the newcomer keeps the node's labels answering to the
	// object that already owns them.
	var list hearthrackv1beta1.HearthNodeList
	if err := r.List(ctx, &list); err != nil {
		// Failing open here would defeat the guard, so fail closed and retry
		// on the next reconcile.
		return nodePhaseUnclassified, "Cannot verify node ownership: " + err.Error(), false
	}
	for i := range list.Items {
		other := &list.Items[i]
		if other.UID == fn.UID {
			continue
		}
		name := other.Spec.Hostname
		if name == "" {
			name = other.Name
		}
		if name != nodeName {
			continue
		}
		if other.CreationTimestamp.Time.Before(fn.CreationTimestamp.Time) {
			return nodePhaseUnclassified,
				"Node " + nodeName + " is already classified by HearthNode " + other.Namespace + "/" + other.Name, false
		}
	}
	return "", "", true
}

// reconcileOnline syncs Kubernetes Node readiness back into the HearthNode status.
func (r *HearthNodeReconciler) reconcileOnline(ctx context.Context, fn *hearthrackv1beta1.HearthNode) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	nodeName := fn.Spec.Hostname
	if nodeName == "" {
		nodeName = fn.Name
	}

	var node corev1.Node
	if err := r.Get(ctx, types.NamespacedName{Name: nodeName}, &node); err != nil {
		if apierrors.IsNotFound(err) {
			return r.awaitNode(ctx, fn, nodeName)
		}
		return ctrl.Result{}, err
	}

	base := node.DeepCopy()
	if node.Labels == nil {
		node.Labels = make(map[string]string)
	}
	applyNodeLabel(node.Labels, nodeLabelRack, fn.Spec.Rack)
	applyNodeLabel(node.Labels, nodeLabelZone, fn.Spec.Zone)
	applyNodeLabel(node.Labels, nodeLabelServiceClass, string(fn.Spec.ServiceClass))
	applyNodeLabel(node.Labels, nodeLabelRole, fn.Spec.Role)
	rdma := ""
	if fn.Spec.RDMAInterface != "" {
		rdma = "true"
	}
	applyNodeLabel(node.Labels, nodeLabelRDMA, rdma)
	// The old topology.kubernetes.io/rack key is removed here as well as in
	// reconcileDelete, so an existing node relabels itself on its next
	// reconcile rather than carrying both keys until someone deletes the
	// HearthNode.
	delete(node.Labels, "topology.kubernetes.io/rack")
	if err := r.Patch(ctx, &node, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, fmt.Errorf("patching node labels: %w", err)
	}

	phase := nodePhase(&node)
	patch := client.MergeFrom(fn.DeepCopy())
	fn.Status.ObservedGeneration = fn.Generation
	fn.Status.NodeName = node.Name
	fn.Status.Capacity = node.Status.Capacity
	fn.Status.Allocatable = node.Status.Allocatable
	fn.Status.KubeletVersion = node.Status.NodeInfo.KubeletVersion
	meta.SetStatusCondition(&fn.Status.Conditions, metav1.Condition{
		Type:               conditionTypeReady,
		Status:             conditionStatus(phase == nodePhaseOnline),
		Reason:             phase,
		Message:            "Synced from k8s Node",
		ObservedGeneration: fn.Generation,
	})
	if err := r.Status().Patch(ctx, fn, patch); err != nil {
		return ctrl.Result{}, err
	}

	eventType := corev1.EventTypeNormal
	if phase != nodePhaseOnline {
		eventType = corev1.EventTypeWarning
	}
	r.Recorder.Event(fn, eventType, phase, fmt.Sprintf("Node %s is %s", nodeName, phase))
	log.Info("Reconciled HearthNode", "phase", phase, "nodeName", nodeName)
	return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
}

func (r *HearthNodeReconciler) reconcileDelete(ctx context.Context, fn *hearthrackv1beta1.HearthNode) (ctrl.Result, error) {
	nodeName := fn.Spec.Hostname
	if nodeName == "" {
		nodeName = fn.Name
	}

	var node corev1.Node
	if err := r.Get(ctx, types.NamespacedName{Name: nodeName}, &node); err == nil {
		base := node.DeepCopy()
		for _, key := range hearthNodeLabels {
			delete(node.Labels, key)
		}
		// The pre-freeze key, for nodes labelled before F12.
		delete(node.Labels, "topology.kubernetes.io/rack")
		if err := r.Patch(ctx, &node, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
	}

	controllerutil.RemoveFinalizer(fn, hearthNodeFinalizer)
	return ctrl.Result{}, r.Update(ctx, fn)
}

func (r *HearthNodeReconciler) setPhase(ctx context.Context, fn *hearthrackv1beta1.HearthNode, phase, msg string) error {
	patch := client.MergeFrom(fn.DeepCopy())
	fn.Status.ObservedGeneration = fn.Generation
	// Status is derived from the phase rather than hardcoded to False, so
	// setPhase(ctx, fn, nodePhaseOnline, ...) stays honest if it is ever
	// called that way. Today every caller passes a non-Online phase.
	meta.SetStatusCondition(&fn.Status.Conditions, metav1.Condition{
		Type:               conditionTypeReady,
		Status:             conditionStatus(phase == nodePhaseOnline),
		Reason:             phase,
		Message:            msg,
		ObservedGeneration: fn.Generation,
	})
	return r.Status().Patch(ctx, fn, patch)
}

func nodePhase(node *corev1.Node) string {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			switch c.Status {
			case corev1.ConditionTrue:
				return nodePhaseOnline
			case corev1.ConditionFalse:
				return nodePhaseDegraded
			}
		}
	}
	return "Offline"
}

// SetupWithManager sets up the controller with the Manager.
func (r *HearthNodeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hearthrackv1beta1.HearthNode{}).
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(r.nodeToHearthNode)).
		Named("hearthnode").
		Complete(r)
}

func (r *HearthNodeReconciler) nodeToHearthNode(ctx context.Context, obj client.Object) []reconcile.Request {
	var list hearthrackv1beta1.HearthNodeList
	if err := r.List(ctx, &list); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, fn := range list.Items {
		name := fn.Spec.Hostname
		if name == "" {
			name = fn.Name
		}
		if name == obj.GetName() {
			reqs = append(reqs, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: fn.Name, Namespace: fn.Namespace},
			})
		}
	}
	return reqs
}
