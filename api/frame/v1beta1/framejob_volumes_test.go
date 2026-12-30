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
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// TestReadsSecret: only a Secret reference needs the opt-in; ConfigMaps, the
// downward API and literal values keep working in any namespace.
func TestReadsSecret(t *testing.T) {
	ref := corev1.LocalObjectReference{Name: "x"}
	cases := map[string]struct {
		c    *ContainerSpec
		want bool
	}{
		"nil":         {nil, false},
		"literal env": {&ContainerSpec{Env: []corev1.EnvVar{{Name: "A", Value: "b"}}}, false},
		"configMapKeyRef": {&ContainerSpec{Env: []corev1.EnvVar{{Name: "A", ValueFrom: &corev1.EnvVarSource{
			ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: ref, Key: "k"}}}}}, false},
		"fieldRef": {&ContainerSpec{Env: []corev1.EnvVar{{Name: "A", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}}}, false},
		"configMapRef": {&ContainerSpec{EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: ref}}}}, false},
		"secretKeyRef": {&ContainerSpec{Env: []corev1.EnvVar{{Name: "A", Value: "b"}, {Name: "B", ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: ref, Key: "k"}}}}}, true},
		"secretRef": {&ContainerSpec{EnvFrom: []corev1.EnvFromSource{
			{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: ref}},
			{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: ref}}}}, true},
	}
	for name, tc := range cases {
		if got := tc.c.ReadsSecret(); got != tc.want {
			t.Errorf("%s: ReadsSecret() = %v, want %v", name, got, tc.want)
		}
	}
}
