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

// JobVolumesNamespaceLabel opts a namespace into HearthJob PVC volumes when it
// carries JobVolumesAllowed. Mounting a claim through the controller gives a
// HearthJob's creator every claim of the namespace, and hearthrack:operators may
// create HearthJobs in any namespace, so PVC volumes fail closed: only a
// cluster administrator, who can label namespaces, opens one.
const (
	JobVolumesNamespaceLabel = "hearthrack.com/job-volumes"
	JobVolumesAllowed        = "allowed"
)

// MountsClaim reports whether the container job mounts a PersistentVolumeClaim.
func (c *ContainerSpec) MountsClaim() bool {
	if c == nil {
		return false
	}
	for _, v := range c.Volumes {
		if v.PersistentVolumeClaim != nil {
			return true
		}
	}
	return false
}

// NamespaceAllowsClaims reports whether a namespace with these labels may
// host HearthJobs that mount PersistentVolumeClaims.
func NamespaceAllowsClaims(labels map[string]string) bool {
	return labels[JobVolumesNamespaceLabel] == JobVolumesAllowed
}

// JobSecretsNamespaceLabel opts a namespace into HearthJobs that read Secrets
// (env[].valueFrom.secretKeyRef, envFrom[].secretRef) when it carries
// JobSecretsAllowed. Same reasoning as the volume opt-in, and a separate
// label: opening a namespace's claims must not also open its Secrets.
const (
	JobSecretsNamespaceLabel = "hearthrack.com/job-secrets"
	JobSecretsAllowed        = "allowed"
)

// ReadsSecret reports whether the container job takes any environment value
// from a Secret. ConfigMap, downward-API and file references are not Secrets.
func (c *ContainerSpec) ReadsSecret() bool {
	if c == nil {
		return false
	}
	for _, e := range c.Env {
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			return true
		}
	}
	for _, e := range c.EnvFrom {
		if e.SecretRef != nil {
			return true
		}
	}
	return false
}

// NamespaceAllowsSecrets reports whether a namespace with these labels may
// host HearthJobs that read Secrets.
func NamespaceAllowsSecrets(labels map[string]string) bool {
	return labels[JobSecretsNamespaceLabel] == JobSecretsAllowed
}
