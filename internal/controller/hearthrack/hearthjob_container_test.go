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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// This file covers stage 2: the controller dispatching on spec.type for a
// container-substrate HearthJob. hearthjob_controller_test.go's existing
// pipeline-path Describe blocks are untouched by this change — see in
// particular "creates the backing ArgoWorkflow with the job's spec on second
// reconcile" and "deletes the backing Workflow when the HearthJob is deleted
// through the reconciler", which exercise exactly the code path stage 2 was
// not supposed to alter, and which would fail if it had (buildWorkflow was
// not modified, and Reconcile's pipeline body still runs unchanged whenever
// spec.container is nil).

var _ = Describe("HearthJob Controller — container substrate", func() {
	const ns = "default"
	ctx := context.Background()

	r := func() *HearthJobReconciler {
		return &HearthJobReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(100)}
	}

	deleteJob := func(name string) {
		key := types.NamespacedName{Name: name, Namespace: ns}
		fresh := &hearthrackv1beta1.HearthJob{}
		if err := k8sClient.Get(ctx, key, fresh); err == nil {
			fresh.Finalizers = nil
			_ = k8sClient.Update(ctx, fresh)
			_ = k8sClient.Delete(ctx, fresh)
		}
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, key, &hearthrackv1beta1.HearthJob{}))
		}, "5s").Should(BeTrue())
	}

	It("creates a batch/v1 Job on the default scheduler for type=realtime", func() {
		name := "realtime-job"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeRealtime,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())

		_, err := r().Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}) // finalizer
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}) // creates the Job
		Expect(err).NotTo(HaveOccurred())

		k8sJob := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, k8sJob)).To(Succeed(),
			"a batch/v1 Job must actually exist, not merely have avoided an error")
		Expect(k8sJob.Spec.Template.Spec.Containers[0].Image).To(Equal("ghcr.io/example/worker:latest"))
		Expect(k8sJob.Labels["hearthrack.com/workload-type"]).To(Equal("realtime"))

		// Volcano-only fields must not appear on a realtime job. The
		// apiserver's own PodSpec defaulting fills an empty schedulerName
		// with "default-scheduler" (SetDefaults_PodSpec) by the time this
		// Get reads it back, so the meaningful assertion is "not volcano",
		// not "empty".
		Expect(k8sJob.Spec.Template.Spec.SchedulerName).NotTo(Equal("volcano"), "realtime uses the default scheduler")

		fetched := &hearthrackv1beta1.HearthJob{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		Expect(fetched.Status.ContainerJobName).To(Equal(name))
		Expect(fetched.Status.ContainerJobKind).To(Equal("Job.batch"))
		Expect(fetched.Status.ArgoWorkflowName).To(BeEmpty(), "ArgoWorkflowName must not be repurposed for a container job")
		Expect(readyReason(fetched.Status.Conditions)).To(Equal(jobPhaseSubmitted))
	})

	It("creates a batch/v1 Job for type=background", func() {
		name := "background-job"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeBackground,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		k8sJob := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, k8sJob)).To(Succeed())
		Expect(k8sJob.Labels["hearthrack.com/workload-type"]).To(Equal("background"))
	})

	It("wires envFrom into the container and propagates the HearthJob's labels onto the batch/v1 Job and its pod template (GAP 1 + GAP 2)", func() {
		name := "realtime-envfrom-labels"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				// A caller-set label, and one deliberately colliding with a
				// key Hearthrack itself always sets — the collision is the point:
				// Hearthrack's own value must win, never the caller's.
				Labels: map[string]string{
					"app.kubernetes.io/managed-by": "acme",
					"hearthrack.com/job":           "caller-supplied-and-must-be-overwritten",
				},
			},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{
					Image: "ghcr.io/example/worker:latest",
					EnvFrom: []corev1.EnvFromSource{
						// A ConfigMap needs no opt-in: this namespace carries none.
						{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "job-config"}}},
					},
				},
				Type: hearthrackv1beta1.WorkloadTypeRealtime,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req) // finalizer
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req) // creates the Job
		Expect(err).NotTo(HaveOccurred())

		k8sJob := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, k8sJob)).To(Succeed())

		container := k8sJob.Spec.Template.Spec.Containers[0]
		// A job without volumes keeps root's capabilities (builds run apt-get
		// and chown) but never gets an API token.
		Expect(container.SecurityContext).To(BeNil())
		Expect(k8sJob.Spec.Template.Spec.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(k8sJob.Spec.Template.Spec.SecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
		Expect(container.EnvFrom).To(HaveLen(1))
		Expect(container.EnvFrom[0].ConfigMapRef.Name).To(Equal("job-config"),
			"GAP 1: envFrom must reach the container the Job runs, or what it names is silently dropped")

		Expect(k8sJob.Labels).To(HaveKeyWithValue("app.kubernetes.io/managed-by", "acme"),
			"GAP 2: the HearthJob's own labels must land on the created Job so a label-selecting watcher can find it")
		Expect(k8sJob.Labels).To(HaveKeyWithValue("hearthrack.com/job", name),
			"Hearthrack's own label must win the collision, not the caller-supplied value")

		Expect(k8sJob.Spec.Template.Labels).To(HaveKeyWithValue("app.kubernetes.io/managed-by", "acme"),
			"the pod template must carry the same labels as the Job object")
		Expect(k8sJob.Spec.Template.Labels).To(HaveKeyWithValue("hearthrack.com/job", name))
	})

	It("creates a Volcano Job with schedulerName=volcano for type=batch, and degrades with a condition when no SchedulingPolicy matches", func() {
		name := "batch-job-no-policy"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeBatch,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		vj := &unstructured.Unstructured{}
		vj.SetGroupVersionKind(volcanoJobGVK)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, vj)).To(Succeed(),
			"a Volcano Job must actually exist for type=batch")
		schedulerName, _, _ := unstructured.NestedString(vj.Object, "spec", "schedulerName")
		Expect(schedulerName).To(Equal("volcano"))
		_, queueSet, _ := unstructured.NestedString(vj.Object, "spec", "queue")
		Expect(queueSet).To(BeFalse(), "no SchedulingPolicy named hearthrack-batch exists, so spec.queue must be absent (default queue)")

		fetched := &hearthrackv1beta1.HearthJob{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		Expect(fetched.Status.ContainerJobKind).To(Equal("Job.batch.volcano.sh"))
		cond := meta.FindStatusCondition(fetched.Status.Conditions, conditionTypeSchedulingPolicy)
		Expect(cond).NotTo(BeNil(), "a missing SchedulingPolicy must be reported in a condition, never silently")
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("PolicyNotFound"))
	})

	It("resolves the queue from the hearthrack-batch SchedulingPolicy when one exists", func() {
		policy := &hearthrackv1beta1.SchedulingPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "hearthrack-batch", Namespace: ns},
			Spec: hearthrackv1beta1.SchedulingPolicySpec{
				Scheduler: "volcano",
				QueueName: "hpc-queue",
			},
		}
		Expect(k8sClient.Create(ctx, policy)).To(Succeed())
		defer func() {
			fresh := &hearthrackv1beta1.SchedulingPolicy{}
			key := types.NamespacedName{Name: "hearthrack-batch", Namespace: ns}
			if err := k8sClient.Get(ctx, key, fresh); err == nil {
				fresh.Finalizers = nil
				_ = k8sClient.Update(ctx, fresh)
				_ = k8sClient.Delete(ctx, fresh)
			}
		}()

		name := "batch-job-with-policy"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeBatch,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		vj := &unstructured.Unstructured{}
		vj.SetGroupVersionKind(volcanoJobGVK)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, vj)).To(Succeed())
		queue, _, _ := unstructured.NestedString(vj.Object, "spec", "queue")
		Expect(queue).To(Equal("hpc-queue"))

		fetched := &hearthrackv1beta1.HearthJob{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		cond := meta.FindStatusCondition(fetched.Status.Conditions, conditionTypeSchedulingPolicy)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal("Applied"))
	})

	It("wires envFrom into the container and propagates the HearthJob's labels onto the Volcano Job and its pod template (GAP 1 + GAP 2)", func() {
		name := "batch-envfrom-labels"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				Labels: map[string]string{
					"app.kubernetes.io/managed-by": "acme",
					"hearthrack.com/job":           "caller-supplied-and-must-be-overwritten",
				},
			},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{
					Image: "ghcr.io/example/worker:latest",
					EnvFrom: []corev1.EnvFromSource{
						{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "job-config"}}},
					},
				},
				Type: hearthrackv1beta1.WorkloadTypeBatch,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		vj := &unstructured.Unstructured{}
		vj.SetGroupVersionKind(volcanoJobGVK)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, vj)).To(Succeed())

		tasks, found, err := unstructured.NestedSlice(vj.Object, "spec", "tasks")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(tasks).To(HaveLen(1))
		task, ok := tasks[0].(map[string]any)
		Expect(ok).To(BeTrue())

		containers, found, err := unstructured.NestedSlice(task, "template", "spec", "containers")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(containers).To(HaveLen(1))
		container, ok := containers[0].(map[string]any)
		Expect(ok).To(BeTrue())

		envFrom, found, err := unstructured.NestedSlice(container, "envFrom")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue(), "GAP 1: envFrom must reach the Volcano Job's container template")
		Expect(envFrom).To(HaveLen(1))

		Expect(vj.GetLabels()).To(HaveKeyWithValue("app.kubernetes.io/managed-by", "acme"),
			"GAP 2: the HearthJob's own labels must land on the created Volcano Job")
		Expect(vj.GetLabels()).To(HaveKeyWithValue("hearthrack.com/job", name),
			"Hearthrack's own label must win the collision, not the caller-supplied value")

		templateLabels, found, err := unstructured.NestedStringMap(task, "template", "metadata", "labels")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(templateLabels).To(HaveKeyWithValue("app.kubernetes.io/managed-by", "acme"))
		Expect(templateLabels).To(HaveKeyWithValue("hearthrack.com/job", name))
	})

	// freshNamespace creates a namespace of its own for a volume test, opted
	// into PVC volumes or not, and drops the test's HearthJob finalizer after.
	freshNamespace := func(name string, optIn bool) string {
		nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if optIn {
			nsObj.Labels = map[string]string{hearthrackv1beta1.JobVolumesNamespaceLabel: hearthrackv1beta1.JobVolumesAllowed}
		}
		Expect(k8sClient.Create(ctx, nsObj)).To(Succeed())
		DeferCleanup(func() {
			fj := &hearthrackv1beta1.HearthJob{}
			if k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: name}, fj) == nil {
				fj.Finalizers = nil
				_ = k8sClient.Update(ctx, fj)
				_ = k8sClient.Delete(ctx, fj)
			}
		})
		return name
	}

	It("creates no workload for a PVC job until an administrator opts the namespace in", func() {
		ns := freshNamespace("pvc-not-opted-in", false)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: ns, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{
					Image: "ghcr.io/example/worker:latest",
					Volumes: []hearthrackv1beta1.JobVolume{{Name: "data", MountPath: "/data",
						PersistentVolumeClaim: &hearthrackv1beta1.JobPVCSource{ClaimName: "someone-elses-data"}}},
				},
				Type: hearthrackv1beta1.WorkloadTypeRealtime,
			},
		}
		// Created straight through the API, as an object
		// stored before the webhook would be: the controller alone must hold.
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: ns, Namespace: ns}}
		for range 3 {
			_, err := r().Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &batchv1.Job{}))).To(BeTrue(),
			"no Job may mount the claim in a namespace that is not opted in")
		Expect(k8sClient.Get(ctx, req.NamespacedName, job)).To(Succeed())
		cond := meta.FindStatusCondition(job.Status.Conditions, conditionTypeVolumesAllowed)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("cluster administrator"))
		Expect(cond.Message).To(ContainSubstring(hearthrackv1beta1.JobVolumesNamespaceLabel))
		Expect(readyReason(job.Status.Conditions)).To(Equal(jobPhaseSubmitted))

		nsObj := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ns}, nsObj)).To(Succeed())
		nsObj.Labels = map[string]string{hearthrackv1beta1.JobVolumesNamespaceLabel: hearthrackv1beta1.JobVolumesAllowed}
		Expect(k8sClient.Update(ctx, nsObj)).To(Succeed())
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, &batchv1.Job{})).To(Succeed())
		Expect(k8sClient.Get(ctx, req.NamespacedName, job)).To(Succeed())
		Expect(meta.FindStatusCondition(job.Status.Conditions, conditionTypeVolumesAllowed)).To(BeNil())
	})

	DescribeTable("creates no workload for a job that reads a Secret until an administrator opts the namespace in",
		func(name string, c hearthrackv1beta1.ContainerSpec) {
			ns := freshNamespace(name, false)
			c.Image = "ghcr.io/example/worker:latest"
			job := &hearthrackv1beta1.HearthJob{
				ObjectMeta: metav1.ObjectMeta{Name: ns, Namespace: ns},
				Spec:       hearthrackv1beta1.HearthJobSpec{Container: &c, Type: hearthrackv1beta1.WorkloadTypeRealtime},
			}
			// Straight through the API, as a job stored
			// before this rule: the controller alone must hold.
			Expect(k8sClient.Create(ctx, job)).To(Succeed())
			req := ctrl.Request{NamespacedName: types.NamespacedName{Name: ns, Namespace: ns}}
			reconcileAndExpectNoJob := func(why string) {
				for range 2 {
					_, err := r().Reconcile(ctx, req)
					Expect(err).NotTo(HaveOccurred())
				}
				Expect(apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &batchv1.Job{}))).To(BeTrue(), why)
			}
			reconcileAndExpectNoJob("no pod may read a Secret in a namespace that is not opted in")
			Expect(k8sClient.Get(ctx, req.NamespacedName, job)).To(Succeed())
			cond := meta.FindStatusCondition(job.Status.Conditions, conditionTypeSecretsAllowed)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Message).To(ContainSubstring("cluster administrator"))
			Expect(cond.Message).To(ContainSubstring(hearthrackv1beta1.JobSecretsNamespaceLabel + "=" + hearthrackv1beta1.JobSecretsAllowed))
			Expect(cond.Message).To(ContainSubstring("created before"))
			Expect(readyReason(job.Status.Conditions)).To(Equal(jobPhaseSubmitted))

			nsObj := &corev1.Namespace{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ns}, nsObj)).To(Succeed())
			nsObj.Labels = map[string]string{hearthrackv1beta1.JobVolumesNamespaceLabel: hearthrackv1beta1.JobVolumesAllowed}
			Expect(k8sClient.Update(ctx, nsObj)).To(Succeed())
			reconcileAndExpectNoJob("the volume opt-in must not open a namespace's Secrets")

			nsObj.Labels = map[string]string{hearthrackv1beta1.JobSecretsNamespaceLabel: hearthrackv1beta1.JobSecretsAllowed}
			Expect(k8sClient.Update(ctx, nsObj)).To(Succeed())
			_, err := r().Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			k8sJob := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, req.NamespacedName, k8sJob)).To(Succeed())
			got := k8sJob.Spec.Template.Spec.Containers[0]
			Expect(got.Env).To(Equal(c.Env), "the opted-in job keeps its Secret references")
			Expect(got.EnvFrom).To(Equal(c.EnvFrom))
			Expect(k8sClient.Get(ctx, req.NamespacedName, job)).To(Succeed())
			Expect(meta.FindStatusCondition(job.Status.Conditions, conditionTypeSecretsAllowed)).To(BeNil())
		},
		Entry("envFrom secretRef", "secret-envfrom", hearthrackv1beta1.ContainerSpec{
			EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "objectstore-creds"}}}},
		}),
		Entry("env secretKeyRef", "secret-keyref", hearthrackv1beta1.ContainerSpec{
			Env: []corev1.EnvVar{{Name: "TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "objectstore-creds"}, Key: "token"}}}},
		}),
	)

	DescribeTable("carries deadline, node selector and volumes into a locked-down pod in the HearthJob's own namespace",
		func(name string, wt hearthrackv1beta1.WorkloadType, podSpecPath []string) {
			ns := freshNamespace(name, true)
			size := resource.MustParse("1Gi")
			job := &hearthrackv1beta1.HearthJob{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
				Spec: hearthrackv1beta1.HearthJobSpec{
					Container: &hearthrackv1beta1.ContainerSpec{
						Image:                 "ghcr.io/example/worker:latest",
						ActiveDeadlineSeconds: new(int64(600)),
						NodeSelector:          map[string]string{"example.com/pool": "gpu"},
						Volumes: []hearthrackv1beta1.JobVolume{
							{Name: "data", MountPath: "/data", ReadOnly: true,
								PersistentVolumeClaim: &hearthrackv1beta1.JobPVCSource{ClaimName: "dataset"}},
							{Name: "scratch", MountPath: "/scratch",
								EmptyDir: &hearthrackv1beta1.JobEmptyDirSource{SizeLimit: &size}},
						},
					},
					Type: wt,
				},
			}
			Expect(k8sClient.Create(ctx, job)).To(Succeed())
			req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
			for range 2 { // finalizer, then the workload
				_, err := r().Reconcile(ctx, req)
				Expect(err).NotTo(HaveOccurred())
			}

			obj := &unstructured.Unstructured{}
			obj.SetGroupVersionKind(containerObjectGVK(wt))
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, obj)).To(Succeed())
			Expect(obj.GetNamespace()).To(Equal(job.Namespace), "the workload must live beside its HearthJob")

			var raw map[string]any
			if wt == hearthrackv1beta1.WorkloadTypeBatch {
				tasks, _, _ := unstructured.NestedSlice(obj.Object, "spec", "tasks")
				Expect(tasks).To(HaveLen(1))
				raw, _, _ = unstructured.NestedMap(tasks[0].(map[string]any), podSpecPath...)
			} else {
				raw, _, _ = unstructured.NestedMap(obj.Object, podSpecPath...)
			}
			var pod corev1.PodSpec
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &pod)).To(Succeed())

			Expect(pod.ActiveDeadlineSeconds).To(HaveValue(Equal(int64(600))))
			Expect(pod.NodeSelector).To(Equal(job.Spec.Container.NodeSelector))
			Expect(pod.Tolerations).To(BeEmpty(), "a node selector must not come with a way past taints")
			Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
			Expect(pod.SecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
			sc := pod.Containers[0].SecurityContext
			Expect(sc.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
			Expect(sc.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")))
			Expect(sc.Privileged).To(BeNil())

			// Every volume the pod gets is one the HearthJob declared, from one
			// of the two allowed sources, mounted where the HearthJob said.
			Expect(pod.Volumes).To(HaveLen(len(job.Spec.Container.Volumes)))
			mounts := map[string]corev1.VolumeMount{}
			for _, m := range pod.Containers[0].VolumeMounts {
				mounts[m.Name] = m
			}
			for i, want := range job.Spec.Container.Volumes {
				got := pod.Volumes[i]
				Expect(got.Name).To(Equal(want.Name))
				Expect(got.HostPath).To(BeNil())
				Expect(got.Projected).To(BeNil())
				Expect(got.CSI).To(BeNil())
				if want.PersistentVolumeClaim != nil {
					Expect(got.PersistentVolumeClaim.ClaimName).To(Equal(want.PersistentVolumeClaim.ClaimName))
					Expect(got.PersistentVolumeClaim.ReadOnly).To(Equal(want.ReadOnly))
				} else {
					Expect(got.EmptyDir).NotTo(BeNil())
					Expect(got.EmptyDir.SizeLimit.Cmp(*want.EmptyDir.SizeLimit)).To(BeZero())
				}
				Expect(mounts).To(HaveKey(want.Name))
				Expect(mounts[want.Name].MountPath).To(Equal(want.MountPath))
				Expect(mounts[want.Name].ReadOnly).To(Equal(want.ReadOnly))
			}
		},
		Entry("batch/v1 Job", "pod-fields-realtime", hearthrackv1beta1.WorkloadTypeRealtime, []string{"spec", "template", "spec"}),
		Entry("Volcano Job", "pod-fields-batch", hearthrackv1beta1.WorkloadTypeBatch, []string{"template", "spec"}),
	)

	It("holds creation and reports Suspended when spec.suspended is true before any object exists", func() {
		name := "held-job"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeRealtime,
				Suspended: true,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, &batchv1.Job{}))).To(BeTrue(),
			"suspended=true before creation must hold the Job, not create it")

		fetched := &hearthrackv1beta1.HearthJob{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		Expect(readyReason(fetched.Status.Conditions)).To(Equal(jobPhaseSuspended))
	})

	It("syncs spec.suspend live onto an already-created batch/v1 Job (realtime/background)", func() {
		name := "live-suspend-job"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeRealtime,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req) // creates the Job
		Expect(err).NotTo(HaveOccurred())

		fetched := &hearthrackv1beta1.HearthJob{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		fetched.Spec.Suspended = true
		Expect(k8sClient.Update(ctx, fetched)).To(Succeed())

		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		k8sJob := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, k8sJob)).To(Succeed())
		Expect(k8sJob.Spec.Suspend).NotTo(BeNil())
		Expect(*k8sJob.Spec.Suspend).To(BeTrue(), "a running batch/v1 Job supports live spec.suspend, unlike Volcano")

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		Expect(readyReason(fetched.Status.Conditions)).To(Equal(jobPhaseSuspended))
	})

	It("reports SuspendApplied=False rather than lying Suspended when a running Volcano Job is asked to pause", func() {
		name := "batch-cant-suspend"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeBatch,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req) // creates the Volcano Job
		Expect(err).NotTo(HaveOccurred())

		// Drive the backing Volcano Job to Running so the phase read below is
		// not just the empty-phase default.
		vj := &unstructured.Unstructured{}
		vj.SetGroupVersionKind(volcanoJobGVK)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, vj)).To(Succeed())
		Expect(unstructured.SetNestedField(vj.Object, "Running", "status", "state", "phase")).To(Succeed())
		Expect(k8sClient.Update(ctx, vj)).To(Succeed())

		fetched := &hearthrackv1beta1.HearthJob{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		fetched.Spec.Suspended = true
		Expect(k8sClient.Update(ctx, fetched)).To(Succeed())

		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		Expect(readyReason(fetched.Status.Conditions)).To(Equal(jobPhaseRunning),
			"Ready must keep reporting the real phase, not silently claim Suspended")
		cond := meta.FindStatusCondition(fetched.Status.Conditions, conditionTypeSuspendApplied)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("VolcanoLiveSuspendUnsupported"))
	})

	It("deletes the backing batch/v1 Job when the HearthJob is deleted", func() {
		name := "delete-realtime"
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeRealtime,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, &batchv1.Job{})).To(Succeed(),
			"the Job must exist before we can prove it gets deleted")

		Expect(k8sClient.Delete(ctx, job)).To(Succeed())
		_, err = r().Reconcile(ctx, req) // runs reconcileContainerDelete
		Expect(err).NotTo(HaveOccurred())

		// batch/v1 Job carries the batch.kubernetes.io/job-tracking
		// finalizer, added by the API server's own Job registry strategy at
		// create time (unconditionally, not behind a feature gate on modern
		// Kubernetes). The job-controller normally removes it once it has
		// GC'd the Job's pods, but envtest runs only the apiserver — no
		// controller-manager — so that finalizer is never lifted and the
		// object stays present with a DeletionTimestamp forever. What this
		// test can actually prove, and does, is that reconcileContainerDelete
		// issued the real delete request against the right object, not that
		// Kubernetes finished tearing it down — that half needs a
		// controller this suite does not run.
		jobKey := types.NamespacedName{Name: name, Namespace: ns}
		k8sJobAfter := &batchv1.Job{}
		err = k8sClient.Get(ctx, jobKey, k8sJobAfter)
		if err == nil {
			Expect(k8sJobAfter.DeletionTimestamp).NotTo(BeNil(),
				"reconcileContainerDelete must delete the backing Job, not just drop the finalizer")
		} else {
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		}
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, &hearthrackv1beta1.HearthJob{}))
		}, "5s").Should(BeTrue())
	})

	It("deletes the backing Volcano Job when the HearthJob is deleted", func() {
		name := "delete-batch"
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeBatch,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		vj := &unstructured.Unstructured{}
		vj.SetGroupVersionKind(volcanoJobGVK)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, vj)).To(Succeed(),
			"the Volcano Job must exist before we can prove it gets deleted")

		Expect(k8sClient.Delete(ctx, job)).To(Succeed())
		_, err = r().Reconcile(ctx, req) // runs reconcileContainerDelete
		Expect(err).NotTo(HaveOccurred())

		vjAfter := &unstructured.Unstructured{}
		vjAfter.SetGroupVersionKind(volcanoJobGVK)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, vjAfter))).To(BeTrue())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, &hearthrackv1beta1.HearthJob{}))
		}, "5s").Should(BeTrue())
	})

	It("adds the finalizer on a container-substrate HearthJob exactly like the pipeline path", func() {
		name := "finalizer-container"
		defer deleteJob(name)
		job := &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "ghcr.io/example/worker:latest"},
				Type:      hearthrackv1beta1.WorkloadTypeRealtime,
			},
		}
		Expect(k8sClient.Create(ctx, job)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
		_, err := r().Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		fetched := &hearthrackv1beta1.HearthJob{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, fetched)).To(Succeed())
		Expect(controllerutil.ContainsFinalizer(fetched, hearthJobFinalizer)).To(BeTrue())
	})
})

var _ = Describe("batchJobPhase", func() {
	makeJob := func(conditions []any, active int64) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{}}
		if conditions != nil {
			_ = unstructured.SetNestedSlice(obj.Object, conditions, "status", "conditions")
		}
		_ = unstructured.SetNestedField(obj.Object, active, "status", "active")
		return obj
	}
	trueCond := func(t string) map[string]any {
		return map[string]any{"type": t, "status": "True"}
	}

	It("maps a True Complete condition to Completed", func() {
		Expect(batchJobPhase(makeJob([]any{trueCond("Complete")}, 0), false)).To(Equal(jobPhaseCompleted))
	})

	It("maps a True Failed condition to Failed", func() {
		Expect(batchJobPhase(makeJob([]any{trueCond("Failed")}, 0), false)).To(Equal(jobPhaseFailed))
	})

	It("ignores a False condition", func() {
		cond := map[string]any{"type": "Complete", "status": "False"}
		Expect(batchJobPhase(makeJob([]any{cond}, 1), false)).To(Equal(jobPhaseRunning))
	})

	It("maps active>0 with no terminal condition to Running", func() {
		Expect(batchJobPhase(makeJob(nil, 3), false)).To(Equal(jobPhaseRunning))
	})

	It("maps no active pods and no terminal condition to Submitted", func() {
		Expect(batchJobPhase(makeJob(nil, 0), false)).To(Equal(jobPhaseSubmitted))
	})

	It("reports Suspended over Running when suspended=true and not terminal", func() {
		Expect(batchJobPhase(makeJob(nil, 3), true)).To(Equal(jobPhaseSuspended))
	})

	It("does not let suspended override a terminal condition", func() {
		Expect(batchJobPhase(makeJob([]any{trueCond("Complete")}, 0), true)).To(Equal(jobPhaseCompleted))
	})
})

var _ = Describe("volcanoJobPhase", func() {
	makePhase := func(phase string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{}}
		if phase != "" {
			_ = unstructured.SetNestedField(obj.Object, phase, "status", "state", "phase")
		}
		return obj
	}

	It("maps Completed to Completed", func() {
		Expect(volcanoJobPhase(makePhase("Completed"))).To(Equal(jobPhaseCompleted))
	})

	DescribeTable("maps failure-adjacent phases to Failed",
		func(phase string) { Expect(volcanoJobPhase(makePhase(phase))).To(Equal(jobPhaseFailed)) },
		Entry("Failed", "Failed"),
		Entry("Terminating", "Terminating"),
		Entry("Terminated", "Terminated"),
		Entry("Aborting", "Aborting"),
		Entry("Aborted", "Aborted"),
	)

	DescribeTable("maps in-progress phases to Running",
		func(phase string) { Expect(volcanoJobPhase(makePhase(phase))).To(Equal(jobPhaseRunning)) },
		Entry("Running", "Running"),
		Entry("Restarting", "Restarting"),
		Entry("Completing", "Completing"),
	)

	It("maps Pending and empty/unknown to Submitted", func() {
		Expect(volcanoJobPhase(makePhase("Pending"))).To(Equal(jobPhaseSubmitted))
		Expect(volcanoJobPhase(makePhase(""))).To(Equal(jobPhaseSubmitted))
		Expect(volcanoJobPhase(makePhase("SomethingNew"))).To(Equal(jobPhaseSubmitted))
	})
})

var _ = Describe("containerObjectGVK and schedulingPolicyNameForType", func() {
	It("maps realtime and background to batch/v1 Job", func() {
		Expect(containerObjectGVK(hearthrackv1beta1.WorkloadTypeRealtime)).To(Equal(batchJobGVK))
		Expect(containerObjectGVK(hearthrackv1beta1.WorkloadTypeBackground)).To(Equal(batchJobGVK))
	})

	It("maps batch to the Volcano Job GVK", func() {
		Expect(containerObjectGVK(hearthrackv1beta1.WorkloadTypeBatch)).To(Equal(volcanoJobGVK))
	})

	It("names the SchedulingPolicy by convention hearthrack-<type>", func() {
		Expect(schedulingPolicyNameForType(hearthrackv1beta1.WorkloadTypeBatch)).To(Equal("hearthrack-batch"))
		Expect(schedulingPolicyNameForType(hearthrackv1beta1.WorkloadTypeRealtime)).To(Equal("hearthrack-realtime"))
	})
})

var _ = Describe("jobVolumes", func() {
	// An object stored before the CEL rules reaches here, so the
	// function itself must hold the PVC-or-emptyDir line.
	It("drops an item with no source and keeps one source when both are set", func() {
		vols, mounts := jobVolumes([]hearthrackv1beta1.JobVolume{
			{Name: "none", MountPath: "/none"},
			{Name: "both", MountPath: "/both",
				PersistentVolumeClaim: &hearthrackv1beta1.JobPVCSource{ClaimName: "c"},
				EmptyDir:              &hearthrackv1beta1.JobEmptyDirSource{}},
		})
		Expect(vols).To(HaveLen(1))
		Expect(mounts).To(HaveLen(1))
		Expect(vols[0].Name).To(Equal("both"))
		Expect(mounts[0].Name).To(Equal("both"))
		Expect(vols[0].PersistentVolumeClaim).NotTo(BeNil())
		Expect(vols[0].EmptyDir).To(BeNil(), "a pod volume carries exactly one source")
	})
})

var _ = Describe("buildBatchJob", func() {
	makeJob := func(priority string, suspended bool) *hearthrackv1beta1.HearthJob {
		return &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: "cjob", Namespace: "ctrl-ns"},
			Spec: hearthrackv1beta1.HearthJobSpec{
				Container: &hearthrackv1beta1.ContainerSpec{Image: "img:tag"},
				Type:      hearthrackv1beta1.WorkloadTypeRealtime,
				Priority:  priority,
				Suspended: suspended,
			},
		}
	}

	It("does not force a PriorityClass beyond what spec.priority maps to (orthogonality, design 3.1)", func() {
		job := makeJob("high", false)
		podSpec := map[string]any{}
		wf := buildBatchJob(job, podSpec, map[string]any{})
		pc, _, _ := unstructured.NestedString(wf.Object, "spec", "template", "spec", "priorityClassName")
		Expect(pc).To(Equal("hearthrack-high"), "priority alone decides the PriorityClass, same as every other substrate")
	})

	It("sets backoffLimit=0", func() {
		wf := buildBatchJob(makeJob("", false), map[string]any{}, map[string]any{})
		backoff, _, _ := unstructured.NestedInt64(wf.Object, "spec", "backoffLimit")
		Expect(backoff).To(Equal(int64(0)))
	})

	It("sets spec.suspend from Suspended", func() {
		wf := buildBatchJob(makeJob("", true), map[string]any{}, map[string]any{})
		suspend, _, _ := unstructured.NestedBool(wf.Object, "spec", "suspend")
		Expect(suspend).To(BeTrue())
	})
})
