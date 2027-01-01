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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// HearthStorageSpec declares one storage entry, in the sense Proxmox VE gives
// the word: a typed, named place where volumes of declared content types can
// live, available on some set of nodes.
type HearthStorageSpec struct {
	// Type is what backs this entry. NFS and iSCSI are deliberately out of
	// this lot: neither exists in the park, and a backend nobody runs is a
	// backend nobody tests.
	// +kubebuilder:validation:Enum=ceph-rbd;ceph-bucket;local-path
	Type string `json:"type"`

	// Content is what may be stored here — a list, not a single value: a
	// Ceph pool legitimately holds both workload volumes and model
	// artifacts, and forcing a choice would just produce a second entry on
	// the same pool.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=5
	// +kubebuilder:validation:items:Enum=workload;model;backup;artifact;scratch
	Content []string `json:"content"`

	// StorageClassName is the StorageClass this entry owns or adopts.
	// +kubebuilder:validation:MaxLength=253
	StorageClassName string `json:"storageClassName"`

	// AdoptExisting must be set explicitly for an entry naming a
	// StorageClass Hearthrack did not create. Without it, admission refuses:
	// the cluster's existing classes carry production volumes, and an
	// entry that silently took ownership of one would delete it on its own
	// deletion. An adopted entry owns nothing and deletes nothing.
	// +optional
	AdoptExisting bool `json:"adoptExisting,omitempty"`

	// Nodes empty means every node. A non-empty list names the nodes where
	// this entry is available — the local/shared distinction made concrete.
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Nodes []string `json:"nodes,omitempty"`
}

// StorageCapacity reports usable space first. Raw is optional and never
// stands alone: the park's capacity incident came from reading raw numbers
// on a pool whose replication divides them by three.
type StorageCapacity struct {
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Usable string `json:"usable,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Used string `json:"used,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Raw string `json:"raw,omitempty"`
}

// ClaimCounts is the gap between the policy and the cluster: how many PVCs
// use this entry's class, and how many of them carry the usage label the
// content-type webhook selects on. A large Total with a zero Labelled is
// the normal state on the day the webhook lands, and is meant to be read,
// not fixed automatically.
type ClaimCounts struct {
	Total    int32 `json:"total,omitempty"`
	Labelled int32 `json:"labelled,omitempty"`
}

type HearthStorageStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Shared is derived from Type, never declared. ceph-* entries are
	// shared; local-path is not. It lives in status because a user who
	// could write it could declare a local disk shared and have Hearthrack
	// believe it.
	// +optional
	Shared bool `json:"shared,omitempty"`

	// +optional
	// +kubebuilder:validation:Enum=Ready;Degraded;Unknown
	Phase string `json:"phase,omitempty"`

	// +optional
	Capacity *StorageCapacity `json:"capacity,omitempty"`

	// +optional
	Claims *ClaimCounts `json:"claims,omitempty"`

	// Adopted records that this entry did not create its StorageClass, and
	// therefore must never delete it.
	// +optional
	Adopted bool `json:"adopted,omitempty"`

	// CephPlacement is what Prometheus does not export about the Ceph
	// cluster behind a ceph-* entry: each pool's min_size and CRUSH rule,
	// each OSD's CRUSH weight, read from the ceph-mgr dashboard API with a
	// dedicated read-only account. Nil on a local-path entry.
	// +optional
	CephPlacement *CephPlacement `json:"cephPlacement,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// CephPlacement is one read of the ceph-mgr dashboard API.
type CephPlacement struct {
	// State is Collected, NotConfigured (no dashboard account Secret: the
	// normal state until one is created), Error (the last read failed, in
	// whole or in part; Message says why and a list that could not be read
	// is the last good one, dated by its own *ReadAt — never zeroed, which
	// would read as weight 0) or AuthRefused (the dashboard refused the
	// account: no login is attempted again until the account in the Secret
	// changes — Ceph's failed-login counter only resets on a successful
	// login, so every retry brings the lockout closer). The refusal itself
	// is kept in the hearthrack-ceph-dashboard-state Secret, never here.
	// +kubebuilder:validation:Enum=Collected;NotConfigured;Error;AuthRefused
	State string `json:"state"`
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Message string `json:"message,omitempty"`
	// CollectedAt is when every list was last read in the same pass.
	// +optional
	CollectedAt *metav1.Time `json:"collectedAt,omitempty"`
	// PoolsReadAt, OSDsReadAt and RulesReadAt date each list on its own:
	// after a partial read they differ, and the stale one says so.
	// +optional
	PoolsReadAt *metav1.Time `json:"poolsReadAt,omitempty"`
	// +optional
	OSDsReadAt *metav1.Time `json:"osdsReadAt,omitempty"`
	// +optional
	RulesReadAt *metav1.Time `json:"rulesReadAt,omitempty"`
	// CertificateNotAfter is when the certificate pinned in the account
	// Secret (ca.crt) expires — the earliest, if it holds several. The
	// Storage screen warns 30 days before.
	// +optional
	CertificateNotAfter *metav1.Time `json:"certificateNotAfter,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Pools []CephPoolPlacement `json:"pools,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=256
	OSDs []CephOSDWeight `json:"osds,omitempty"`
}

// CephPoolPlacement is one pool's replication and placement rule.
type CephPoolPlacement struct {
	// +kubebuilder:validation:MaxLength=128
	Name    string `json:"name"`
	Size    int32  `json:"size,omitempty"`
	MinSize int32  `json:"minSize,omitempty"`
	// CrushRule is "<id> <name>" (e.g. "0 replicated_rule").
	// +optional
	// +kubebuilder:validation:MaxLength=160
	CrushRule string `json:"crushRule,omitempty"`
}

// CephOSDWeight is one OSD's CRUSH weight. A string, "%.4f", because CRDs
// carry no float type safely; 0 is a real weight here (an OSD that takes no
// data), never "unknown" — an OSD with no weight is simply absent.
type CephOSDWeight struct {
	ID int32 `json:"id"`
	// +kubebuilder:validation:MaxLength=16
	CrushWeight string `json:"crushWeight"`
	// +optional
	// +kubebuilder:validation:MaxLength=32
	DeviceClass string `json:"deviceClass,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=fstor
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=".spec.type"
// +kubebuilder:printcolumn:name="Class",type=string,JSONPath=".spec.storageClassName"
// +kubebuilder:printcolumn:name="Shared",type=boolean,JSONPath=".status.shared"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Usable",type=string,JSONPath=".status.capacity.usable"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// HearthStorage is the Schema for the hearthstorages API.
type HearthStorage struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec HearthStorageSpec `json:"spec,omitempty"`

	// +optional
	Status HearthStorageStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// HearthStorageList contains a list of HearthStorage.
type HearthStorageList struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []HearthStorage `json:"items"`
}

func init() {
	SchemeBuilder.Register(&HearthStorage{}, &HearthStorageList{})
}

// UsageLabel is the label a PersistentVolumeClaim carries to declare what
// it is for. It is also the objectSelector of the content-type webhook:
// a PVC without it is never sent to admission at all, which is what makes
// enforcement opt-in per object rather than a cluster-wide flag day.
const UsageLabel = "hearthrack.com/usage"

// SharedForType derives status.shared from the type. It lives in the API
// package, not the webhook, so nothing anywhere can set it from a spec, and
// so the controller (which also needs it) has one definition to call rather
// than a second copy that could drift from the webhook's.
func SharedForType(t string) bool {
	switch t {
	case "ceph-rbd", "ceph-bucket":
		return true
	default:
		return false
	}
}
