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

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/storage"
)

// PatchObservedDisks writes disks into the status of whichever HearthMachine
// names nodeName in spec.nodeRef, and recomputes the divergences against
// that machine's BMC drive list.
//
// It writes status.storage and status.network and nothing else. HearthMachine.status has two
// writers — this one and the machine controller — and a CRD status patch is
// a JSON merge patch, which replaces an array wholesale. The same two
// mechanisms as PatchObserved are therefore load-bearing here, and neither
// is sufficient alone:
//
//  1. The object is re-read inside the retry loop rather than patched from
//     a caller's copy. The caller's copy comes from the top of a tick that
//     spends seconds in nsenter running lsblk; a patch built from it
//     reverts every field the controller wrote in between — power state,
//     sensors, event log, the whole inventory.
//
//  2. The patch carries a resourceVersion precondition, so a controller
//     write landing between the read and the patch is a 409 that
//     RetryOnConflict redoes, not a silent revert.
//
// A node no HearthMachine claims is an error, never a silent no-op: a
// machine registered without a nodeRef is a misconfiguration the operator
// has to see, and an agent that swallowed it would leave the disks screen
// permanently empty with nothing to explain why.
func PatchObservedDisks(
	ctx context.Context,
	c client.Client,
	nodeName string,
	disks []hearthrackv1beta1.ObservedDisk,
) error {
	return PatchObservedStorage(ctx, c, nodeName, disks, nil, nil)
}

// PatchObservedStorage is PatchObservedDisks plus the node's local storage
// stacks (ZFS, md, LVM), written into status.storage.local in the same
// patch, so the disks and the stacks built on them always describe one
// agent cycle. A nil local (no collection has completed yet, or a caller
// that does not read the stacks) keeps whatever status.storage.local holds.
// The node's links ride in the same patch, status.network, so a cycle costs
// one write; nil leaves them as they are.
//
// A one-shot call: it looks the machine up from scratch. The agent's loop
// uses an OwnMachine, which remembers it.
func PatchObservedStorage(
	ctx context.Context,
	c client.Client,
	nodeName string,
	disks []hearthrackv1beta1.ObservedDisk,
	local *hearthrackv1beta1.LocalStorage,
	network *hearthrackv1beta1.MachineNetwork,
) error {
	return (&OwnMachine{Client: c, Node: nodeName}).PublishStorage(ctx, disks, local, network)
}

// unclaimedRelist is how long a node no HearthMachine claims waits before
// listing them again, plus up to a fifth of it at random so a fleet of
// unclaimed nodes does not list in step.
const unclaimedRelist = time.Minute

// OwnMachine is the HearthMachine whose spec.nodeRef names Node, found once
// and then read by name. It outlives the ticks, like the collectors.
//
// Listing every HearthMachine on every tick of every node costs the API
// server nodes x machines objects per cycle; a Get by name costs one. The
// list only runs to find the machine the first time, after it is deleted or
// stops naming this node, and at most every unclaimedRelist on a node no
// machine claims. No label or field selector: either one is still a
// server-side scan of every object, and a label would need a writer and a
// migration of the existing objects.
type OwnMachine struct {
	Client client.Client
	Node   string
	// Now is the clock (tests); nil means time.Now.
	Now func() time.Time

	key       client.ObjectKey
	listAfter time.Time
}

func (o *OwnMachine) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// get reads the machine: by name when it is known, by a list otherwise.
func (o *OwnMachine) get(ctx context.Context) (*hearthrackv1beta1.HearthMachine, error) {
	if o.key.Name != "" {
		var m hearthrackv1beta1.HearthMachine
		err := o.Client.Get(ctx, o.key, &m)
		switch {
		case err == nil && m.Spec.NodeRef == o.Node:
			return &m, nil
		case err == nil || apierrors.IsNotFound(err):
			// Deleted, or now names another node: look again, now.
			o.key = client.ObjectKey{}
		default:
			return nil, fmt.Errorf("reading HearthMachine %s: %w", o.key, err)
		}
	}
	unclaimed := fmt.Errorf("no HearthMachine has spec.nodeRef %q", o.Node)
	if o.now().Before(o.listAfter) {
		return nil, unclaimed
	}
	var machines hearthrackv1beta1.HearthMachineList
	if err := o.Client.List(ctx, &machines); err != nil {
		return nil, fmt.Errorf("listing HearthMachines: %w", err)
	}
	for i := range machines.Items {
		if machines.Items[i].Spec.NodeRef == o.Node {
			o.key = client.ObjectKeyFromObject(&machines.Items[i])
			return &machines.Items[i], nil
		}
	}
	o.listAfter = o.now().Add(unclaimedRelist + rand.N(unclaimedRelist/5))
	return nil, unclaimed
}

// PublishStorage is PatchObservedStorage on the remembered machine.
func (o *OwnMachine) PublishStorage(
	ctx context.Context,
	disks []hearthrackv1beta1.ObservedDisk,
	local *hearthrackv1beta1.LocalStorage,
	network *hearthrackv1beta1.MachineNetwork,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		target, err := o.get(ctx)
		if err != nil {
			return err
		}

		base := target.DeepCopy()
		var bmcDrives []hearthrackv1beta1.DriveInfo
		if target.Status.Inventory != nil {
			bmcDrives = target.Status.Inventory.Drives
		}
		now := metav1.NewTime(o.now())
		if local == nil && target.Status.Storage != nil {
			local = target.Status.Storage.Local
		}
		target.Status.Storage = &hearthrackv1beta1.MachineStorage{
			Observed:    disks,
			Divergences: storage.Join(bmcDrives, disks),
			ObservedAt:  &now,
			Local:       local,
		}
		if network != nil {
			target.Status.Network = network
		}

		// Nothing that matters changed and the report is recent: no write.
		// When it is written, it is the whole fresh read with its own dates,
		// never a bare observedAt bump, so observedAt still dates the disks
		// next to it for the destructive guards that read them.
		if age := now.Sub(observedAt(base)); age >= 0 && age < storage.AgentRepublishAfter &&
			sameReport(base.Status, target.Status) {
			return nil
		}

		return o.Client.Status().Patch(ctx, target, client.MergeFromWithOptions(
			base, client.MergeFromWithOptimisticLock{},
		))
	})
}

func observedAt(m *hearthrackv1beta1.HearthMachine) time.Time {
	if m.Status.Storage == nil || m.Status.Storage.ObservedAt == nil {
		return time.Time{}
	}
	return m.Status.Storage.ObservedAt.Time
}

// sameReport compares the two halves of status the agent writes, without
// what moves on every read of a healthy node: the read dates, the traffic
// windows and the interface counters they are computed from, and the bytes
// used in pools, datasets and thin volumes. Those are refreshed by the
// heartbeat. Everything else, a disk, its occupancy, a pool's health or scan,
// an array's sync, a link's state, is written on the tick it changes.
//
// Compared as the JSON the API server keeps, not with DeepEqual: one side
// comes back from the server with dates cut to the second (a SMART read is
// dated to the nanosecond in memory) and empty lists dropped.
func sameReport(a, b hearthrackv1beta1.HearthMachineStatus) bool {
	as, an := stableReport(a)
	bs, bn := stableReport(b)
	ja, errA := json.Marshal([]any{as, an})
	jb, errB := json.Marshal([]any{bs, bn})
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

func stableReport(st hearthrackv1beta1.HearthMachineStatus) (*hearthrackv1beta1.MachineStorage, *hearthrackv1beta1.MachineNetwork) {
	s, n := st.Storage.DeepCopy(), st.Network.DeepCopy()
	if s != nil {
		s.ObservedAt = nil
		if l := s.Local; l != nil {
			l.ZFS.ReadAt, l.MD.ReadAt, l.LVM.ReadAt = nil, nil, nil
			for i := range l.ZFS.Pools {
				l.ZFS.Pools[i].AllocatedBytes, l.ZFS.Pools[i].FreeBytes = 0, 0
			}
			for i := range l.ZFS.Datasets {
				d := &l.ZFS.Datasets[i]
				d.UsedBytes, d.AvailBytes, d.ReferBytes = 0, 0, 0
			}
			for i := range l.LVM.LVs {
				l.LVM.LVs[i].DataPercent = ""
			}
		}
	}
	if n != nil {
		n.ObservedAt = nil
		for i := range n.Interfaces {
			x := &n.Interfaces[i]
			x.Traffic, x.RxErrors, x.TxErrors, x.RxDropped, x.TxDropped = nil, 0, 0, 0, 0
		}
		for i := range n.Bonds {
			n.Bonds[i].Traffic = nil
		}
	}
	return s, n
}
