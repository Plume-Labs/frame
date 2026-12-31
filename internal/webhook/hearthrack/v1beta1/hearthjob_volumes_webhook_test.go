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

package v1beta1

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

var _ = Describe("HearthJob PVC volumes need a namespace opt-in", func() {
	claimJob := func(ns, name string, vol hearthrackv1beta1.JobVolume) *hearthrackv1beta1.HearthJob {
		return &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: hearthrackv1beta1.HearthJobSpec{Container: &hearthrackv1beta1.ContainerSpec{
				Image: "ghcr.io/example/worker:latest", Volumes: []hearthrackv1beta1.JobVolume{vol},
			}},
		}
	}
	pvc := hearthrackv1beta1.JobVolume{Name: "data", MountPath: "/data",
		PersistentVolumeClaim: &hearthrackv1beta1.JobPVCSource{ClaimName: "dataset"}}
	scratch := hearthrackv1beta1.JobVolume{Name: "scratch", MountPath: "/scratch",
		EmptyDir: &hearthrackv1beta1.JobEmptyDirSource{}}

	It("refuses a PVC in a namespace without the label, and admits it once labelled", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fj-volumes-optin"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ns) })

		err := k8sClient.Create(ctx, claimJob(ns.Name, "claim-refused", pvc))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(hearthrackv1beta1.JobVolumesNamespaceLabel))

		// An emptyDir reaches nothing outside the pod: no opt-in needed.
		empty := claimJob(ns.Name, "emptydir-admitted", scratch)
		Expect(k8sClient.Create(ctx, empty)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, empty) })

		patch := client.MergeFrom(ns.DeepCopy())
		ns.Labels = map[string]string{hearthrackv1beta1.JobVolumesNamespaceLabel: hearthrackv1beta1.JobVolumesAllowed}
		Expect(k8sClient.Patch(ctx, ns, patch)).To(Succeed())
		admitted := claimJob(ns.Name, "claim-admitted", pvc)
		Eventually(func() error { return k8sClient.Create(ctx, admitted) }, "10s").Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, admitted) })
	})
})

var _ = Describe("HearthJob Secret references need a namespace opt-in", func() {
	ref := corev1.LocalObjectReference{Name: "objectstore-creds"}
	job := func(ns, name string, c hearthrackv1beta1.ContainerSpec) *hearthrackv1beta1.HearthJob {
		c.Image = "ghcr.io/example/worker:latest"
		return &hearthrackv1beta1.HearthJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       hearthrackv1beta1.HearthJobSpec{Container: &c},
		}
	}
	envFromSecret := hearthrackv1beta1.ContainerSpec{EnvFrom: []corev1.EnvFromSource{
		{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: ref}}}}
	keyRef := hearthrackv1beta1.ContainerSpec{Env: []corev1.EnvVar{{Name: "TOKEN", ValueFrom: &corev1.EnvVarSource{
		SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: ref, Key: "token"}}}}}
	configMap := hearthrackv1beta1.ContainerSpec{EnvFrom: []corev1.EnvFromSource{
		{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "job-config"}}}}}
	setLabels := func(ns *corev1.Namespace, labels map[string]string) {
		patch := client.MergeFrom(ns.DeepCopy())
		ns.Labels = labels
		Expect(k8sClient.Patch(ctx, ns, patch)).To(Succeed())
	}

	It("refuses a Secret reference without the label, admits a ConfigMap, and admits Secrets once labelled", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fj-secrets-optin"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ns) })

		for name, c := range map[string]hearthrackv1beta1.ContainerSpec{"envfrom-refused": envFromSecret, "keyref-refused": keyRef} {
			err := k8sClient.Create(ctx, job(ns.Name, name, c))
			Expect(err).To(HaveOccurred(), name)
			Expect(err.Error()).To(ContainSubstring(hearthrackv1beta1.JobSecretsNamespaceLabel))
		}

		cm := job(ns.Name, "configmap-admitted", configMap)
		Expect(k8sClient.Create(ctx, cm)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cm) })

		// The volume opt-in does not open the namespace's Secrets.
		setLabels(ns, map[string]string{hearthrackv1beta1.JobVolumesNamespaceLabel: hearthrackv1beta1.JobVolumesAllowed})
		Consistently(func() error { return k8sClient.Create(ctx, job(ns.Name, "volumes-label-only", envFromSecret)) },
			"2s").Should(HaveOccurred())

		setLabels(ns, map[string]string{hearthrackv1beta1.JobSecretsNamespaceLabel: hearthrackv1beta1.JobSecretsAllowed})
		admitted := job(ns.Name, "secret-admitted", keyRef)
		Eventually(func() error { return k8sClient.Create(ctx, admitted) }, "10s").Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, admitted) })
	})

	It("still admits a metadata update of a stored job whose namespace is not opted in, but not a new Secret reference", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fj-secrets-update",
			Labels: map[string]string{hearthrackv1beta1.JobSecretsNamespaceLabel: hearthrackv1beta1.JobSecretsAllowed}}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ns) })
		stored := job(ns.Name, "stored", envFromSecret)
		Eventually(func() error { return k8sClient.Create(ctx, stored) }, "10s").Should(Succeed())
		DeferCleanup(func() {
			stored.Finalizers = nil
			_ = k8sClient.Update(ctx, stored)
			_ = k8sClient.Delete(ctx, stored)
		})
		setLabels(ns, nil)

		// The controller adds and removes its finalizer with an update: a job
		// stored before the opt-in existed must stay deletable.
		Eventually(func() error {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(stored), stored); err != nil {
				return err
			}
			stored.Finalizers = []string{"hearthrack.com/test"}
			return k8sClient.Update(ctx, stored)
		}, "10s").Should(Succeed())

		Eventually(func() error {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(stored), stored); err != nil {
				return err
			}
			stored.Spec.Container.Env = keyRef.Env
			return k8sClient.Update(ctx, stored)
		}, "10s").Should(MatchError(ContainSubstring(hearthrackv1beta1.JobSecretsNamespaceLabel)))
	})
})
