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
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	framev1beta1 "github.com/hearthrack/hearthrack/api/frame/v1beta1"
	"github.com/hearthrack/hearthrack/internal/scheduling"
)

const frameJobFinalizer = "frame.plume-labs.io/framejob"

// FrameJob phases. They are the Reason on the Ready condition, and the value
// api/frame/v1alpha1's conversion projects back out as the legacy
// status.phase for a v1alpha1 reader. Do not write a reason here that is not
// one of these, with one exception: jobPhaseArgoMissing, below, which
// a pipeline job reports while Argo Workflows is not installed.
const (
	jobPhaseSubmitted = "Submitted"
	jobPhaseRunning   = "Running"
	jobPhaseSuspended = "Suspended"
	jobPhaseCompleted = "Completed"
	jobPhaseFailed    = "Failed"
)

// podStateError is the "Error" state a container runtime or a Ceph pool
// reports for something that failed.
const podStateError = "Error"

// setJobReady writes the one condition a FrameJob carries. Ready is True only
// on Completed: a job that failed an hour ago must not read as healthy, which
// is precisely what the old write-once Submitted=True condition did (F3).
func setJobReady(job *framev1beta1.FrameJob, phase, message string) {
	meta.SetStatusCondition(&job.Status.Conditions, metav1.Condition{
		Type:               conditionTypeReady,
		Status:             conditionStatus(phase == jobPhaseCompleted),
		Reason:             phase,
		Message:            message,
		ObservedGeneration: job.Generation,
	})
}

var argoWorkflowGVK = schema.GroupVersionKind{
	Group:   "argoproj.io",
	Version: "v1alpha1",
	Kind:    "Workflow",
}

// batchJobGVK and volcanoJobGVK are the two primitives a container-substrate
// FrameJob can create (see containerObjectGVK in framejob_container.go).
// batch/v1 is a built-in Kubernetes API and is always present; Volcano's is
// a third-party CRD that may not be, matching how
// schedulingpolicy_controller.go already treats it as optionally absent
// (reconcileQueue's "Queue CRD may not be installed — degrade rather than
// hard-fail"). That asymmetry is why only batchJobGVK is watched in
// SetupWithManager below.
var (
	batchJobGVK   = schema.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"}
	volcanoJobGVK = schema.GroupVersionKind{Group: "batch.volcano.sh", Version: "v1alpha1", Kind: "Job"}
)

// conditionTypeSchedulingPolicy and conditionTypeSuspendApplied are
// additive condition types alongside Ready — see the doc on
// FrameJobStatus.Conditions for what each means and why neither repurposes
// an existing field or reason.
const (
	conditionTypeSchedulingPolicy = "SchedulingPolicyResolved"
	conditionTypeSuspendApplied   = "SuspendApplied"
	// conditionTypeVolumesAllowed is False while a job that mounts a PVC
	// waits for its namespace to be opted in; absent otherwise.
	conditionTypeVolumesAllowed = "VolumesAllowed"
	// conditionTypeSecretsAllowed is False while a job that reads a Secret
	// waits for its namespace to be opted in; absent otherwise.
	conditionTypeSecretsAllowed = "SecretsAllowed"
)

// FrameJobReconciler reconciles a FrameJob object
type FrameJobReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=frame.plume-labs.io,resources=framejobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=frame.plume-labs.io,resources=framejobs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=frame.plume-labs.io,resources=framejobs/finalizers,verbs=update
// +kubebuilder:rbac:groups=frame.plume-labs.io,resources=schedulingpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch
// +kubebuilder:rbac:groups=argoproj.io,resources=workflows,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch.volcano.sh,resources=jobs,verbs=get;list;watch;create;update;patch;delete

func (r *FrameJobReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var job framev1beta1.FrameJob
	if err := r.Get(ctx, req.NamespacedName, &job); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !job.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &job)
	}

	if !controllerutil.ContainsFinalizer(&job, frameJobFinalizer) {
		controllerutil.AddFinalizer(&job, frameJobFinalizer)
		return ctrl.Result{}, r.Update(ctx, &job)
	}

	// Stage 2 dispatch: pipeline and container are CEL-enforced mutually
	// exclusive (stage 1's has(self.pipeline) != has(self.container) rule),
	// so this is the same test that rule already relies on. The container
	// path lives entirely in framejob_container.go as a sibling to the
	// pipeline body below, not a refactor merging the two — the pipeline
	// path is the only one in production use today, and the surest way to
	// leave its behaviour unchanged while three more substrates are added is
	// to not touch its code at all. See framejob_controller_test.go's
	// existing pipeline-path coverage, which this change does not modify.
	if job.Spec.Container != nil {
		return r.reconcileContainer(ctx, &job)
	}

	// The Workflow lives beside its FrameJob. spec.namespace is gone (F5):
	// with the operator holding cluster-wide workflow CRUD it let a caller
	// direct creation into any namespace.
	ns := job.Namespace

	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(argoWorkflowGVK)
	err := r.Get(ctx, types.NamespacedName{Name: job.Name, Namespace: ns}, existing)
	if isArgoMissing(err) {
		return r.reportArgoMissing(ctx, &job)
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}

	if apierrors.IsNotFound(err) {
		wf := buildWorkflow(&job)
		if err := r.Create(ctx, wf); err != nil {
			if isArgoMissing(err) {
				return r.reportArgoMissing(ctx, &job)
			}
			return ctrl.Result{}, fmt.Errorf("creating ArgoWorkflow: %w", err)
		}
		r.Recorder.Event(&job, corev1.EventTypeNormal, "WorkflowCreated", fmt.Sprintf("ArgoWorkflow %s/%s created", ns, job.Name))
		log.Info("Created ArgoWorkflow", "name", job.Name, "namespace", ns)

		patch := client.MergeFrom(job.DeepCopy())
		job.Status.ObservedGeneration = job.Generation
		job.Status.ArgoWorkflowName = job.Name
		now := metav1.Now()
		job.Status.StartTime = &now
		setJobReady(&job, jobPhaseSubmitted, fmt.Sprintf("ArgoWorkflow %s/%s created", ns, job.Name))
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.Status().Patch(ctx, &job, patch)
	}

	// Sync spec.suspend onto the existing Workflow when it diverges.
	if err := r.syncSuspend(ctx, existing, job.Spec.Suspended); err != nil {
		log.Error(err, "Failed to sync suspend field")
	}

	phase := workflowPhase(existing, job.Spec.Suspended)
	phaseChanged := readyReason(job.Status.Conditions) != phase
	// Also patch on a bare generation bump with no phase change (e.g. a
	// spec-only edit that doesn't affect the derived phase): otherwise
	// status.observedGeneration would go stale exactly when a client most
	// needs it — to tell whether the controller has caught up with the spec
	// it is looking at right now.
	if phaseChanged || job.Status.ObservedGeneration != job.Generation {
		patch := client.MergeFrom(job.DeepCopy())
		job.Status.ObservedGeneration = job.Generation
		if phaseChanged {
			job.Status.Message = workflowMessage(existing)
			if phase == jobPhaseCompleted || phase == jobPhaseFailed {
				now := metav1.Now()
				job.Status.CompletionTime = &now
			}
			setJobReady(&job, phase, job.Status.Message)
		}
		if err := r.Status().Patch(ctx, &job, patch); err != nil {
			return ctrl.Result{}, err
		}
		if phaseChanged {
			eventType := corev1.EventTypeNormal
			if phase == jobPhaseFailed {
				eventType = corev1.EventTypeWarning
			}
			r.Recorder.Event(&job, eventType, "Phase"+phase, fmt.Sprintf("Job phase changed to %s", phase))
			switch phase {
			case jobPhaseCompleted:
				frameJobCompleted.Inc()
			case jobPhaseFailed:
				frameJobFailed.Inc()
			}
		}
	}

	if phase == jobPhaseCompleted || phase == jobPhaseFailed {
		log.Info("Job terminal", "phase", phase)
		return ctrl.Result{}, nil
	}

	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func (r *FrameJobReconciler) syncSuspend(ctx context.Context, wf *unstructured.Unstructured, suspended bool) error {
	current, _, _ := unstructured.NestedBool(wf.Object, "spec", "suspend")
	if current == suspended {
		return nil
	}
	patch := client.MergeFrom(wf.DeepCopy())
	if err := unstructured.SetNestedField(wf.Object, suspended, "spec", "suspend"); err != nil {
		return err
	}
	return r.Patch(ctx, wf, patch)
}

func (r *FrameJobReconciler) reconcileDelete(ctx context.Context, job *framev1beta1.FrameJob) (ctrl.Result, error) {
	// See the note on Reconcile's dispatch: pipeline and container are
	// mutually exclusive, so the same test picks the right cleanup path.
	if job.Spec.Container != nil {
		return r.reconcileContainerDelete(ctx, job)
	}
	ns := job.Namespace
	wf := &unstructured.Unstructured{}
	wf.SetGroupVersionKind(argoWorkflowGVK)
	wf.SetName(job.Name)
	wf.SetNamespace(ns)
	// Without the Argo CRD there is no Workflow to clean up: the job must still
	// be deletable, or its finalizer would block it forever.
	if err := r.Delete(ctx, wf); client.IgnoreNotFound(err) != nil && !isArgoMissing(err) {
		return ctrl.Result{}, err
	}
	controllerutil.RemoveFinalizer(job, frameJobFinalizer)
	return ctrl.Result{}, r.Update(ctx, job)
}

// jobPhaseArgoMissing is the Ready reason of a pipeline FrameJob on a cluster
// where Argo Workflows is not installed.
const jobPhaseArgoMissing = "ArgoWorkflowsMissing"

// argoMissingRetry is how often a pipeline job waits for Argo to appear. Long
// on purpose: installing Argo is an operator action, not a transient fault.
const argoMissingRetry = 5 * time.Minute

// isArgoMissing reports whether err means the workflows.argoproj.io API is not
// served by the cluster (no CRD), as opposed to a transient or RBAC failure.
func isArgoMissing(err error) bool {
	return err != nil && meta.IsNoMatchError(err)
}

// reportArgoMissing records a clear, non-failing status on a pipeline FrameJob
// instead of returning an error: an error would put the job in the controller's
// exponential backoff and flood the log, for a condition only an install fixes.
func (r *FrameJobReconciler) reportArgoMissing(ctx context.Context, job *framev1beta1.FrameJob) (ctrl.Result, error) {
	const msg = "Argo Workflows is not installed (CRD workflows.argoproj.io not found); " +
		"pipeline jobs need it, container jobs do not"
	if readyReason(job.Status.Conditions) != jobPhaseArgoMissing || job.Status.ObservedGeneration != job.Generation {
		patch := client.MergeFrom(job.DeepCopy())
		job.Status.ObservedGeneration = job.Generation
		job.Status.Message = msg
		setJobReady(job, jobPhaseArgoMissing, msg)
		if err := r.Status().Patch(ctx, job, patch); err != nil {
			return ctrl.Result{}, err
		}
		r.Recorder.Event(job, corev1.EventTypeWarning, jobPhaseArgoMissing, msg)
	}
	return ctrl.Result{RequeueAfter: argoMissingRetry}, nil
}

// argoWorkflowsServed reports whether the cluster serves the Argo Workflow API.
// Only a definite "no such kind" answers false: any other discovery error
// (API unreachable, timeout) is returned, so a transient failure at start-up
// cannot silently switch the watch off for the life of the pod.
func argoWorkflowsServed(mapper meta.RESTMapper) (bool, error) {
	_, err := mapper.RESTMapping(argoWorkflowGVK.GroupKind(), argoWorkflowGVK.Version)
	switch {
	case err == nil:
		return true, nil
	case meta.IsNoMatchError(err):
		return false, nil
	default:
		return false, fmt.Errorf("discovering the Argo Workflow API: %w", err)
	}
}

func buildWorkflow(job *framev1beta1.FrameJob) *unstructured.Unstructured {
	params := make([]any, 0, 2+len(job.Spec.Parameters))
	params = append(params,
		map[string]any{"name": "gpu-count", "value": strconv.Itoa(int(job.Spec.GPUCount))},
		map[string]any{"name": "service-class", "value": string(job.Spec.ServiceClass)},
	)
	for k, v := range job.Spec.Parameters {
		// string(v), not v: ParameterValue is a named string type and an
		// unstructured.Unstructured may only hold the handful of types
		// runtime.DeepCopyJSONValue knows. Leaving it typed panics on the
		// first DeepCopy the client makes — which is every write.
		params = append(params, map[string]any{"name": k, "value": string(v)})
	}

	labels := map[string]any{
		"frame.plume-labs.io/job":           job.Name,
		"frame.plume-labs.io/job-namespace": job.Namespace,
		"frame.plume-labs.io/pipeline":      job.Spec.Pipeline,
		"frame.plume-labs.io/service-class": string(job.Spec.ServiceClass),
	}

	spec := map[string]any{
		"workflowTemplateRef": map[string]any{
			"name": job.Spec.Pipeline,
		},
		"arguments": map[string]any{
			"parameters": params,
		},
		"suspend": job.Spec.Suspended,
	}
	if pc := scheduling.PriorityClassForJobPriority(job.Spec.Priority); pc != "" {
		spec["priorityClassName"] = pc
	}

	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Workflow",
			"metadata": map[string]any{
				"name":      job.Name,
				"namespace": job.Namespace,
				"labels":    labels,
			},
			"spec": spec,
		},
	}
}

func workflowPhase(wf *unstructured.Unstructured, suspended bool) string {
	phase, _, _ := unstructured.NestedString(wf.Object, "status", "phase")
	if suspended && (phase == jobPhaseRunning || phase == "") {
		return jobPhaseSuspended
	}
	switch phase {
	case "Succeeded":
		return jobPhaseCompleted
	case jobPhaseFailed, podStateError:
		return jobPhaseFailed
	case jobPhaseRunning:
		return jobPhaseRunning
	default:
		return jobPhaseSubmitted
	}
}

func workflowMessage(wf *unstructured.Unstructured) string {
	msg, _, _ := unstructured.NestedString(wf.Object, "status", "message")
	return msg
}

// workflowToFrameJob maps an event on a created object back to the owning
// FrameJob, purely off the frame.plume-labs.io/job(-namespace) labels every
// buildWorkflow/buildBatchJob output carries — nothing about it is
// Workflow-specific, so SetupWithManager reuses it as the map func for the
// batch/v1 Job watch too rather than duplicating an identical function under
// a second name.
func (r *FrameJobReconciler) workflowToFrameJob(_ context.Context, obj client.Object) []reconcile.Request {
	labels := obj.GetLabels()
	name := labels["frame.plume-labs.io/job"]
	ns := labels["frame.plume-labs.io/job-namespace"]
	if name == "" || ns == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}}
}

// SetupWithManager sets up the controller with the Manager.
//
// Only batch/v1 Job is watched alongside the Argo Workflow, not Volcano's.
// controller-runtime's cache starts an informer for every Watch()ed GVK at
// manager start and blocks readiness on it syncing; batch/v1 is a built-in
// API guaranteed to exist, but Volcano's CRD may not be installed at all on
// a cluster that never runs a batch-type FrameJob (the same premise
// schedulingpolicy_controller.go's reconcileQueue already acts on). A static
// Watch on an absent CRD would make the whole operator's readiness — every
// controller it runs, not just this one — depend on Volcano being present.
// Volcano-backed FrameJobs still get their status refreshed; they just do it
// through the same RequeueAfter: 30*time.Second poll every other in-flight
// FrameJob already uses, rather than a push from an informer.
func (r *FrameJobReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&framev1beta1.FrameJob{}).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(r.workflowToFrameJob)).
		Named("framejob")

	// Argo Workflows is optional. A Watch on an absent CRD makes the cache wait
	// for an informer that never syncs and the whole manager exits after the
	// cache-sync timeout, so the watch is added only when the API is served.
	// Pipeline jobs on a cluster without Argo report ArgoWorkflowsMissing and
	// re-check every few minutes and create the Workflow once Argo is there;
	// only the push-based watch needs an operator restart after Argo is installed.
	served, err := argoWorkflowsServed(mgr.GetRESTMapper())
	if err != nil {
		return err
	}
	if served {
		wfType := &unstructured.Unstructured{}
		wfType.SetGroupVersionKind(argoWorkflowGVK)
		b = b.Watches(wfType, handler.EnqueueRequestsFromMapFunc(r.workflowToFrameJob))
	} else {
		logf.Log.WithName("framejob").Info("Argo Workflows CRD not found: pipeline FrameJobs wait for it " +
			"(re-checked every few minutes); restart the operator after installing it to get push-based status")
	}
	return b.Complete(r)
}
