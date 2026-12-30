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

	framev1beta1 "github.com/hearthrack/hearthrack/api/frame/v1beta1"
)

var _ = Describe("FrameJob PVC volumes need a namespace opt-in", func() {
	claimJob := func(ns, name string, vol framev1beta1.JobVolume) *framev1beta1.FrameJob {
		return &framev1beta1.FrameJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: framev1beta1.FrameJobSpec{Container: &framev1beta1.ContainerSpec{
				Image: "ghcr.io/example/worker:latest", Volumes: []framev1beta1.JobVolume{vol},
			}},
		}
	}
	pvc := framev1beta1.JobVolume{Name: "data", MountPath: "/data",
		PersistentVolumeClaim: &framev1beta1.JobPVCSource{ClaimName: "dataset"}}
	scratch := framev1beta1.JobVolume{Name: "scratch", MountPath: "/scratch",
		EmptyDir: &framev1beta1.JobEmptyDirSource{}}

	It("refuses a PVC in a namespace without the label, and admits it once labelled", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fj-volumes-optin"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ns) })

		err := k8sClient.Create(ctx, claimJob(ns.Name, "claim-refused", pvc))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(framev1beta1.JobVolumesNamespaceLabel))

		// An emptyDir reaches nothing outside the pod: no opt-in needed.
		empty := claimJob(ns.Name, "emptydir-admitted", scratch)
		Expect(k8sClient.Create(ctx, empty)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, empty) })

		patch := client.MergeFrom(ns.DeepCopy())
		ns.Labels = map[string]string{framev1beta1.JobVolumesNamespaceLabel: framev1beta1.JobVolumesAllowed}
		Expect(k8sClient.Patch(ctx, ns, patch)).To(Succeed())
		admitted := claimJob(ns.Name, "claim-admitted", pvc)
		Eventually(func() error { return k8sClient.Create(ctx, admitted) }, "10s").Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, admitted) })
	})
})
