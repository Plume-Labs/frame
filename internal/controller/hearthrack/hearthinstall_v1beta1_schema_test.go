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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// These specs go through the real apiserver (k8sClient / envtest, wired in
// suite_test.go), because the thing under test is the CEL rules the
// apiserver compiles — not a Go zero-value fact.
//
// This is a table, not a plain *testing.T table test: a bare Test function in
// this package sharing k8sClient would run as its own top-level Test, and go
// test orders top-level tests by source file name — this file
// (hearthinstall_v1beta1_schema_test.go) sorts before suite_test.go, so it
// would run before BeforeSuite populates k8sClient and panic on a nil
// client. See hearthtask_v1beta1_schema_test.go's header for the same trap,
// found first there. DescribeTable registers into the one suite
// BeforeSuite guards, which is how every sibling schema test in this package
// avoids it.
//
// validHearthInstall returns a complete, accepted mirror/init object; every
// reject case below mutates exactly the field(s) its named rule reads, and
// nothing else, so that a case refused by some other rule is a bug in the
// case, not a pass. Fixture names are prefixed fi-schema- and unique per
// case — lot 1 lost time to a fixture name colliding with another test's
// object and failing with AlreadyExists depending on seed order.
var _ = Describe("HearthInstall v1beta1 schema", func() {
	validHearthInstall := func(name string) *hearthrackv1beta1.HearthInstall {
		return &hearthrackv1beta1.HearthInstall{
			ObjectMeta: metav1.ObjectMeta{Name: "fi-schema-" + name, Namespace: "default"},
			Spec: hearthrackv1beta1.HearthInstallSpec{
				MachineRef:    "bmc-1",
				ConfirmSerial: "SN-001",
				Hostname:      "node-1",
				Network: hearthrackv1beta1.InstallNetwork{
					Address: "192.0.2.210/24",
					Gateway: "192.0.2.1",
					DNS:     []string{"192.0.2.1"},
				},
				Layout: hearthrackv1beta1.InstallLayout{
					Kind: "mirror",
					Disks: []hearthrackv1beta1.InstallDisk{
						{ByID: "/dev/disk/by-id/ata-disk-a", SizeBytes: 500_000_000_000},
						{ByID: "/dev/disk/by-id/ata-disk-b", SizeBytes: 500_000_000_000},
					},
				},
				Cluster: hearthrackv1beta1.InstallCluster{
					Mode:       "init",
					K3sVersion: "v1.30.0+k3s1",
				},
				SSHKeyRef: "install-ssh-key",
			},
		}
	}

	DescribeTable("validates the fields a typo would wipe the wrong disks or join the wrong cluster through",
		func(slug string, mutate func(fi *hearthrackv1beta1.HearthInstall), wantErr string) {
			fi := validHearthInstall(slug)
			mutate(fi)
			err := k8sClient.Create(ctx, fi)
			if wantErr == "" {
				Expect(err).NotTo(HaveOccurred(), "the apiserver rejected a valid spec: %v", err)
				DeferCleanup(func() { _ = k8sClient.Delete(ctx, fi) })
				return
			}
			Expect(err).To(HaveOccurred(), "the apiserver accepted it")
			Expect(err.Error()).To(ContainSubstring(wantErr))
		},

		Entry("accepts a complete mirror, init object", "accept-mirror-init",
			func(fi *hearthrackv1beta1.HearthInstall) {
				// no mutation: validHearthInstall's base is already a
				// complete mirror/init object.
			}, ""),

		Entry("accepts a complete single-disk, join object", "accept-single-disk-join",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Layout = hearthrackv1beta1.InstallLayout{
					Kind:  "single-disk",
					Disks: []hearthrackv1beta1.InstallDisk{{ByID: "/dev/disk/by-id/ata-disk-a", SizeBytes: 500_000_000_000}},
				}
				fi.Spec.Cluster = hearthrackv1beta1.InstallCluster{
					Mode:         "join",
					ServerURL:    "https://192.0.2.10:6443",
					JoinTokenRef: "k3s-join-token",
					K3sVersion:   "v1.30.0+k3s1",
				}
			}, ""),

		Entry("rejects a mirror with one disk", "mirror-one-disk",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Layout.Disks = fi.Spec.Layout.Disks[:1]
			}, "a mirror is exactly two disks"),

		Entry("rejects a mirror with three disks", "mirror-three-disks",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Layout.Disks = append(fi.Spec.Layout.Disks,
					hearthrackv1beta1.InstallDisk{ByID: "/dev/disk/by-id/ata-disk-c", SizeBytes: 500_000_000_000})
			}, "a mirror is exactly two disks"),

		Entry("rejects a single-disk layout with two disks", "single-disk-two-disks",
			func(fi *hearthrackv1beta1.HearthInstall) {
				// Only Kind changes. The base's two disks are left as-is:
				// changing anything about them would risk also tripping the
				// by-id rule below rather than isolating this one.
				fi.Spec.Layout.Kind = "single-disk"
			}, "single-disk is exactly one disk"),

		Entry("rejects a disk named by kernel name", "disk-kernel-name",
			func(fi *hearthrackv1beta1.HearthInstall) {
				// Disk count stays 2 and kind stays mirror, so this cannot
				// also trip either disk-count rule.
				fi.Spec.Layout.Disks[0].ByID = "/dev/sda"
			}, "disks must be named by /dev/disk/by-id, never by kernel name"),

		// The raw layout kind was removed (see InstallLayout's own comment):
		// its CEL did not require disks while the Debian-era partitioning recipe did, so the
		// apiserver accepted a shape the code refused one phase later. What
		// is asserted now is that the enum no longer admits it at all --
		// which is a stronger statement than the rule this replaces, and
		// fails against a CRD where "raw" is still an accepted value.
		Entry("rejects the removed raw layout kind", "raw-kind-removed",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Layout = hearthrackv1beta1.InstallLayout{Kind: "raw", Disks: fi.Spec.Layout.Disks}
			}, "Unsupported value"),

		Entry("rejects mode join with no joinTokenRef", "join-no-token",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Cluster.Mode = "join"
				fi.Spec.Cluster.ServerURL = "https://192.0.2.10:6443"
			}, "joining an existing cluster needs both serverURL and joinTokenRef"),

		Entry("rejects mode join with no serverURL", "join-no-server-url",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Cluster.Mode = "join"
				fi.Spec.Cluster.JoinTokenRef = "k3s-join-token"
			}, "joining an existing cluster needs both serverURL and joinTokenRef"),

		// A machine installed with no resolver cannot reach the archive
		// `updates: security` fetches from, and would fail there -- after
		// curtin has already wiped every named disk (reasoned, not
		// observed). The apiserver refuses it, rather
		// than leaving the controller to refuse one phase later a shape
		// this schema had accepted (the mistake the removed raw layout
		// made).
		Entry("rejects a network with no resolver at all", "dns-empty",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.DNS = nil
			}, "spec.network.dns"),

		Entry("rejects an address that is not CIDR", "address-not-cidr",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Address = "192.0.2.210"
			}, "address must be a CIDR"),

		Entry("rejects a gateway that is not an IP", "gateway-not-ip",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Gateway = "not-an-ip"
			}, "gateway must be an IP address"),

		Entry("accepts a VLAN on an LACP bond", "bond-vlan",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Bond = &hearthrackv1beta1.InstallBond{Members: []hearthrackv1beta1.MACAddress{"52:54:00:AA:00:01", "52:54:00:aa:00:02"}}
				fi.Spec.Network.VLAN = &hearthrackv1beta1.InstallVLAN{ID: 20}
			}, ""),

		Entry("accepts a VLAN on a named port", "vlan-port",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.VLAN = &hearthrackv1beta1.InstallVLAN{ID: 4094, ParentMAC: "52:54:00:aa:00:01"}
			}, ""),

		Entry("rejects a VLAN with no bond and no parentMAC", "vlan-no-parent",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.VLAN = &hearthrackv1beta1.InstallVLAN{ID: 20}
			}, "a VLAN rides on the bond"),

		Entry("rejects a VLAN with both a bond and a parentMAC", "vlan-both-parents",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Bond = &hearthrackv1beta1.InstallBond{Members: []hearthrackv1beta1.MACAddress{"52:54:00:aa:00:01", "52:54:00:aa:00:02"}}
				fi.Spec.Network.VLAN = &hearthrackv1beta1.InstallVLAN{ID: 20, ParentMAC: "52:54:00:aa:00:01"}
			}, "a VLAN rides on the bond"),

		Entry("rejects VLAN 4095", "vlan-4095",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.VLAN = &hearthrackv1beta1.InstallVLAN{ID: 4095, ParentMAC: "52:54:00:aa:00:01"}
			}, "spec.network.vlan.id"),

		Entry("rejects a one-port bond", "bond-one-port",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Bond = &hearthrackv1beta1.InstallBond{Members: []hearthrackv1beta1.MACAddress{"52:54:00:aa:00:01"}}
			}, "spec.network.bond.members"),

		Entry("rejects a bond member named twice in two cases", "bond-twice",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Bond = &hearthrackv1beta1.InstallBond{Members: []hearthrackv1beta1.MACAddress{"52:54:00:aa:00:01", "52:54:00:AA:00:01"}}
			}, "a bond member is named twice"),

		Entry("rejects a member that is not a MAC", "bond-not-mac",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Bond = &hearthrackv1beta1.InstallBond{Members: []hearthrackv1beta1.MACAddress{"52:54:00:aa:00:01", "eno1"}}
			}, "spec.network.bond.members"),

		Entry("rejects the all-zero MAC", "bond-zero-mac",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.Network.Bond = &hearthrackv1beta1.InstallBond{Members: []hearthrackv1beta1.MACAddress{"52:54:00:aa:00:01", "00:00:00:00:00:00"}}
			}, "the all-zero MAC names no port"),

		Entry("rejects an empty confirmSerial", "empty-confirm-serial",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.ConfirmSerial = ""
			}, "spec.confirmSerial"),

		Entry("rejects a bootMode of Bios", "boot-mode-bios",
			func(fi *hearthrackv1beta1.HearthInstall) {
				fi.Spec.BootMode = "Bios"
			}, "spec.bootMode"),
	)
})
