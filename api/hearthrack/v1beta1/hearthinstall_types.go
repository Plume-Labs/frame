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

// HearthInstallSpec is one installation's intent. Every destructive input is
// named explicitly: there is no field here that means "figure it out".
type HearthInstallSpec struct {
	// MachineRef names the HearthMachine whose BMC drives this installation.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:MinLength=1
	MachineRef string `json:"machineRef"`

	// ConfirmSerial is the machine's serial, retyped by hand. The controller
	// refuses unless it equals what Redfish reports at
	// Systems/1.SerialNumber. A typo is a refusal, not an installation
	// somewhere else; this is what catches pointing at the wrong machine.
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:MinLength=1
	ConfirmSerial string `json:"confirmSerial"`

	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Hostname string `json:"hostname"`

	Network InstallNetwork `json:"network"`
	Layout  InstallLayout  `json:"layout"`
	Cluster InstallCluster `json:"cluster"`

	// BootMode is set on the machine rather than inherited. An image that
	// boots in the other mode stays on a black screen and reports nothing.
	// +kubebuilder:validation:Enum=UEFI;Legacy
	// +kubebuilder:default=UEFI
	BootMode string `json:"bootMode,omitempty"`

	// SSHKeyRef names a Secret holding "id" (private) and "id.pub" (public).
	// Only the public half ever reaches an installer image.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:MinLength=1
	SSHKeyRef string `json:"sshKeyRef"`
}

// InstallNetwork is the static network configuration the installer writes.
//
// +kubebuilder:validation:XValidation:rule="!has(self.vlan) || (has(self.bond) != (has(self.vlan.parentMAC) && size(self.vlan.parentMAC) > 0))",message="a VLAN rides on the bond when there is one (leave parentMAC empty), and needs parentMAC to name its port when there is none"
type InstallNetwork struct {
	// +kubebuilder:validation:MaxLength=43
	// +kubebuilder:validation:XValidation:rule="isCIDR(self)",message="address must be a CIDR, e.g. 192.0.2.210/24"
	Address string `json:"address"`
	// +kubebuilder:validation:MaxLength=45
	// +kubebuilder:validation:XValidation:rule="isIP(self)",message="gateway must be an IP address"
	Gateway string `json:"gateway"`
	// DNS resolvers, as IP addresses. At least one is required, and the
	// apiserver says so rather than leaving it to the controller one phase
	// later: with none, the installed system has no resolver and the
	// installer cannot reach the archive it fetches security updates
	// from. The console's own happy path once produced exactly that.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=3
	DNS []string `json:"dns"`

	// Bond and VLAN, when set, are rendered for both the installer and the
	// installed system, and read back by the provision tests: they were once
	// declared here and dropped on the way to the installer.

	// Bond aggregates ports into one LACP (802.3ad) link. The address goes
	// on the bond, or on the VLAN when there is one. The installer still
	// fetches its seed by untagged DHCP on one port first, so the LACP group
	// must pass a lone port's traffic before negotiating (LACP fallback).
	// +optional
	Bond *InstallBond `json:"bond,omitempty"`

	// VLAN tags the address's traffic. Its parent is the bond when there is
	// one, otherwise the port named by parentMAC. The switch port must be
	// hybrid: the VLAN tagged, and the install network untagged with DHCP,
	// which the installer fetches its seed over before the VLAN exists.
	// +optional
	VLAN *InstallVLAN `json:"vlan,omitempty"`
}

// InstallBond is an LACP bond over ports named by permanent MAC address.
// The mode is not a field: LACP is what the switch side is set up for.
//
// +kubebuilder:validation:XValidation:rule="self.members.all(m, self.members.filter(x, x.lowerAscii() == m.lowerAscii()).size() == 1)",message="a bond member is named twice"
type InstallBond struct {
	// Members are the ports' MAC addresses. An install whose machine lacks
	// one is refused before any disk is touched.
	// +kubebuilder:validation:MinItems=2
	// +kubebuilder:validation:MaxItems=8
	// +listType=set
	Members []MACAddress `json:"members"`
}

// InstallVLAN is the tagged VLAN the address lives on.
type InstallVLAN struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=4094
	ID int32 `json:"id"`
	// ParentMAC names the port the VLAN is tagged on when there is no bond.
	// It must be empty with a bond: the VLAN then rides on the bond.
	// +optional
	ParentMAC MACAddress `json:"parentMAC,omitempty"`
}

// MACAddress is a port's MAC address, six hexadecimal pairs.
// +kubebuilder:validation:Pattern=`^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`
// +kubebuilder:validation:MaxLength=17
// +kubebuilder:validation:XValidation:rule="self != '00:00:00:00:00:00'",message="the all-zero MAC names no port"
type MACAddress string

// InstallLayout is the disk layout recipe.
//
// There is no raw escape hatch. It existed, and it could not do its job: a
// review round required it to be a single line (so the installer's on-machine
// disk-size assertion could still be written), and a real disk recipe is
// multi-line. It was also the one kind whose CEL did not require disks,
// while the renderer refused it without them -- so the apiserver accepted a
// shape the code rejected one phase later, after the object existed and the
// operator believed it was valid. An unusual layout is added here as a named
// kind, reviewed, with tests.
//
// +kubebuilder:validation:XValidation:rule="self.kind != 'mirror' || size(self.disks) == 2",message="a mirror is exactly two disks"
// +kubebuilder:validation:XValidation:rule="self.kind != 'single-disk' || size(self.disks) == 1",message="single-disk is exactly one disk"
type InstallLayout struct {
	// +kubebuilder:validation:Enum=single-disk;mirror
	Kind string `json:"kind"`
	// +kubebuilder:validation:MaxItems=8
	Disks []InstallDisk `json:"disks,omitempty"`
}

// InstallDisk names one disk the layout consumes.
type InstallDisk struct {
	// ByID is a /dev/disk/by-id path. Kernel names reorder between boots and
	// between controllers; on the ML350 Gen9, IML entry 1832 warns that
	// residual volume metadata can hide disks from the host, which changes
	// that ordering. Naming /dev/sda means installing on whatever is first
	// that day.
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:XValidation:rule="self.startsWith('/dev/disk/by-id/')",message="disks must be named by /dev/disk/by-id, never by kernel name"
	ByID string `json:"byID"`
	// SizeBytes is asserted on the machine before partitioning.
	// +kubebuilder:validation:Minimum=1
	SizeBytes int64 `json:"sizeBytes"`
}

// InstallCluster says whether this installation starts a cluster or joins
// one that already exists.
//
// +kubebuilder:validation:XValidation:rule="self.mode != 'join' || (has(self.serverURL) && has(self.joinTokenRef))",message="joining an existing cluster needs both serverURL and joinTokenRef; the token lives at /var/lib/rancher/k3s/server/node-token on a server node and must be placed in a Secret first"
type InstallCluster struct {
	// +kubebuilder:validation:Enum=init;join
	Mode string `json:"mode"`
	// +kubebuilder:validation:MaxLength=255
	ServerURL string `json:"serverURL,omitempty"`
	// +kubebuilder:validation:MaxLength=253
	JoinTokenRef string `json:"joinTokenRef,omitempty"`
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:MinLength=1
	K3sVersion string `json:"k3sVersion"`
}

// HearthInstallStatus defines the observed state of HearthInstall.
type HearthInstallStatus struct {
	// +kubebuilder:validation:Enum=Pending;Preparing;MediaAttached;Installing;Installed;Joining;Ready;Failed
	Phase string `json:"phase,omitempty"`
	// +optional
	PhaseSince *metav1.Time `json:"phaseSince,omitempty"`
	// FailedPhase names where it stopped, which is the first thing anyone
	// reading a failure needs.
	// +kubebuilder:validation:MaxLength=32
	FailedPhase string `json:"failedPhase,omitempty"`
	// +kubebuilder:validation:MaxLength=512
	Message string `json:"message,omitempty"`
	// HostKey is pinned on first contact. Hearthrack cannot know it in advance:
	// baking it into the image would make the image a secret carrier.
	// +kubebuilder:validation:MaxLength=512
	HostKey string `json:"hostKey,omitempty"`
	// +kubebuilder:validation:MaxLength=253
	NodeName string `json:"nodeName,omitempty"`
	// KubeconfigSecret names the Secret holding the new cluster's kubeconfig,
	// set only when this installation created a cluster.
	// +kubebuilder:validation:MaxLength=253
	KubeconfigSecret string `json:"kubeconfigSecret,omitempty"`
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=fi
// +kubebuilder:printcolumn:name="Machine",type=string,JSONPath=`.spec.machineRef`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=`.status.nodeName`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// HearthInstall is the Schema for the hearthinstalls API.
type HearthInstall struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec HearthInstallSpec `json:"spec,omitempty"`

	// +optional
	Status HearthInstallStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// HearthInstallList contains a list of HearthInstall.
type HearthInstallList struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard list metadata
	// +optional
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []HearthInstall `json:"items"`
}

func init() {
	SchemeBuilder.Register(&HearthInstall{}, &HearthInstallList{})
}
