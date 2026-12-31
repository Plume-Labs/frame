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
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/storage"
)

// These are plain Go tests, not Ginkgo, and use a fake client rather than
// envtest's k8sClient — the real cross-writer race that matters for this
// function is proved against a real API server in
// internal/controller/hearthrack/hearthmachine_controller_test.go (see that
// file's "l'agent ecrit ses disques sans effacer l'inventaire BMC" and
// "refuse d'ecrire quand aucune HearthMachine ne nomme ce noeud" specs). What
// belongs here is the logic a fake client can exercise honestly: which
// machine gets picked, and what happens when none does.
func newDiskStatusScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := clientgoscheme.Scheme
	if err := hearthrackv1beta1.AddToScheme(s); err != nil {
		t.Fatalf("registering scheme: %v", err)
	}
	return s
}

func TestPatchObservedDisksErrorsWhenNoMachineClaimsTheNode(t *testing.T) {
	c := fake.NewClientBuilder().
		WithScheme(newDiskStatusScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthMachine{}).
		Build()

	err := PatchObservedDisks(context.Background(), c, "node-nobody-claims",
		[]hearthrackv1beta1.ObservedDisk{{Path: "/dev/sda", SerialNumber: "X1", SizeGB: 1, Occupancy: "free"}})
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "no HearthMachine") {
		t.Errorf("error = %q, want it to mention no HearthMachine", err.Error())
	}
}

func TestPatchObservedDisksWritesStorageOnTheClaimingMachine(t *testing.T) {
	m := &hearthrackv1beta1.HearthMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"},
		Spec: hearthrackv1beta1.HearthMachineSpec{
			BMC:     hearthrackv1beta1.BMCSpec{Address: "192.0.2.60", CredentialsRef: "m1-creds", TLS: hearthrackv1beta1.BMCTLSSpec{InsecureSkipVerify: true}},
			NodeRef: "node-1",
		},
	}
	other := &hearthrackv1beta1.HearthMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m2", Namespace: "default"},
		Spec: hearthrackv1beta1.HearthMachineSpec{
			BMC:     hearthrackv1beta1.BMCSpec{Address: "192.0.2.61", CredentialsRef: "m2-creds", TLS: hearthrackv1beta1.BMCTLSSpec{InsecureSkipVerify: true}},
			NodeRef: "node-2",
		},
	}
	c := fake.NewClientBuilder().
		WithScheme(newDiskStatusScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthMachine{}).
		WithObjects(m, other).
		Build()

	disks := []hearthrackv1beta1.ObservedDisk{{Path: "/dev/sdc", SerialNumber: "HDDTST01", SizeGB: 1200, Occupancy: "free"}}
	if err := PatchObservedDisks(context.Background(), c, "node-1", disks); err != nil {
		t.Fatalf("PatchObservedDisks: %v", err)
	}

	var got hearthrackv1beta1.HearthMachine
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(m), &got); err != nil {
		t.Fatalf("Get m1: %v", err)
	}
	if got.Status.Storage == nil {
		t.Fatal("Status.Storage is nil")
	}
	if len(got.Status.Storage.Observed) != 1 || got.Status.Storage.Observed[0].SerialNumber != "HDDTST01" {
		t.Errorf("Observed = %+v, want the one disk passed in", got.Status.Storage.Observed)
	}
	// No BMC inventory was ever written: an empty BMC list says nothing
	// about the node's disks, so the join reports no divergence.
	if len(got.Status.Storage.Divergences) != 0 {
		t.Errorf("Divergences = %+v, want none from an empty BMC list", got.Status.Storage.Divergences)
	}
	if got.Status.Storage.ObservedAt == nil {
		t.Error("ObservedAt is nil")
	}

	var untouched hearthrackv1beta1.HearthMachine
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(other), &untouched); err != nil {
		t.Fatalf("Get m2: %v", err)
	}
	if untouched.Status.Storage != nil {
		t.Errorf("the machine that does not claim node-1 was written too: %+v", untouched.Status.Storage)
	}
}

// A tick whose local-storage collection has not completed yet publishes nil:
// the stacks already in status must stay, not vanish for a cycle.
func TestPatchObservedStorageKeepsTheStacksWhenNoneAreGiven(t *testing.T) {
	m := &hearthrackv1beta1.HearthMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"},
		Spec: hearthrackv1beta1.HearthMachineSpec{
			BMC:     hearthrackv1beta1.BMCSpec{Address: "192.0.2.10", CredentialsRef: "m1-creds"},
			NodeRef: "node-1",
		},
	}
	c := fake.NewClientBuilder().WithScheme(newDiskStatusScheme(t)).WithStatusSubresource(&hearthrackv1beta1.HearthMachine{}).WithObjects(m).Build()
	local := &hearthrackv1beta1.LocalStorage{MD: hearthrackv1beta1.MDStatus{State: hearthrackv1beta1.StackPresent, Arrays: []hearthrackv1beta1.MDArray{{Name: "md0"}}}}
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, local, nil); err != nil {
		t.Fatal(err)
	}
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var got hearthrackv1beta1.HearthMachine
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(m), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Storage.Local == nil || len(got.Status.Storage.Local.MD.Arrays) != 1 {
		t.Fatalf("local = %+v, want the previous stacks kept", got.Status.Storage.Local)
	}
}

func TestStorageAndNetworkShareOnePatch(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := hearthrackv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	fm := &hearthrackv1beta1.HearthMachine{ObjectMeta: metav1.ObjectMeta{Name: "m", Namespace: "d"}, Spec: hearthrackv1beta1.HearthMachineSpec{NodeRef: "node-1"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fm).WithStatusSubresource(fm).Build()
	net := &hearthrackv1beta1.MachineNetwork{Interfaces: []hearthrackv1beta1.NetworkInterface{{Name: "eno1"}}}
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, nil, net); err != nil {
		t.Fatal(err)
	}
	// A cycle that read nothing keeps the last report.
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var got hearthrackv1beta1.HearthMachine
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(fm), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Network == nil || got.Status.Network.Interfaces[0].Name != "eno1" {
		t.Fatalf("%+v", got.Status.Network)
	}
}

// countingClient counts the reads OwnMachine makes, so a test can prove the
// agent's steady state is a Get by name and never a list of every machine.
func countingClient(t *testing.T, objs ...client.Object) (client.Client, *int, *int) {
	t.Helper()
	var lists, gets int
	c := fake.NewClientBuilder().
		WithScheme(newDiskStatusScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthMachine{}).
		WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, o ...client.ListOption) error {
				lists++
				return c.List(ctx, l, o...)
			},
			Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, obj client.Object, o ...client.GetOption) error {
				gets++
				return c.Get(ctx, k, obj, o...)
			},
		}).
		Build()
	return c, &lists, &gets
}

func machineFor(name, node string) *hearthrackv1beta1.HearthMachine {
	return &hearthrackv1beta1.HearthMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       hearthrackv1beta1.HearthMachineSpec{BMC: hearthrackv1beta1.BMCSpec{Address: "192.0.2.70", CredentialsRef: name}, NodeRef: node},
	}
}

func TestOwnMachineListsOnceThenReadsByName(t *testing.T) {
	c, lists, gets := countingClient(t, machineFor("m1", "node-1"), machineFor("m2", "node-2"))
	own := &OwnMachine{Client: c, Node: "node-1"}
	for i := range 20 {
		disks := []hearthrackv1beta1.ObservedDisk{{Path: "/dev/sda", SerialNumber: "S", SizeGB: int32(i + 1)}}
		if err := own.PublishStorage(context.Background(), disks, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if *lists != 1 {
		t.Errorf("%d lists over 20 cycles, want the one that found the machine", *lists)
	}
	if *gets < 19 {
		t.Errorf("%d gets over 20 cycles, want the machine read by name on every cycle after the first", *gets)
	}
}

func TestOwnMachineLooksAgainWhenItsMachineNoLongerNamesTheNode(t *testing.T) {
	c, _, _ := countingClient(t, machineFor("m1", "node-1"))
	own := &OwnMachine{Client: c, Node: "node-1"}
	ctx := context.Background()
	if err := own.PublishStorage(ctx, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var m1 hearthrackv1beta1.HearthMachine
	if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "m1"}, &m1); err != nil {
		t.Fatal(err)
	}
	m1.Spec.NodeRef = "node-9"
	if err := c.Update(ctx, &m1); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, machineFor("m3", "node-1")); err != nil {
		t.Fatal(err)
	}
	if err := own.PublishStorage(ctx, []hearthrackv1beta1.ObservedDisk{{Path: "/dev/sdb", SerialNumber: "NEW"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var m3 hearthrackv1beta1.HearthMachine
	if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "m3"}, &m3); err != nil {
		t.Fatal(err)
	}
	if m3.Status.Storage == nil || len(m3.Status.Storage.Observed) != 1 || m3.Status.Storage.Observed[0].SerialNumber != "NEW" {
		t.Fatalf("the machine that now names node-1 got %+v", m3.Status.Storage)
	}
}

func TestOwnMachineUnclaimedNodeListsAtMostEveryRelist(t *testing.T) {
	c, lists, _ := countingClient(t, machineFor("m2", "node-2"))
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	own := &OwnMachine{Client: c, Node: "node-1", Now: func() time.Time { return now }}
	for range int(unclaimedRelist / (30 * time.Second)) { // ticks inside one relist period
		if err := own.PublishStorage(context.Background(), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "no HearthMachine") {
			t.Fatalf("err = %v, want no HearthMachine", err)
		}
		now = now.Add(30 * time.Second)
	}
	if *lists != 1 {
		t.Fatalf("%d lists in one relist window on an unclaimed node, want 1", *lists)
	}
	now = now.Add(unclaimedRelist + unclaimedRelist/5)
	if err := c.Create(context.Background(), machineFor("m1", "node-1")); err != nil {
		t.Fatal(err)
	}
	if err := own.PublishStorage(context.Background(), nil, nil, nil); err != nil {
		t.Fatalf("a machine created later is not found once the relist is due: %v", err)
	}
	if *lists != 2 {
		t.Fatalf("%d lists, want a second one once the relist is due", *lists)
	}
}

// read is one realistic agent cycle at t: the dates, the traffic windows, the
// interface counters and the bytes used move on every read of a healthy node.
func read(t time.Time, occupancy string) ([]hearthrackv1beta1.ObservedDisk, *hearthrackv1beta1.LocalStorage, *hearthrackv1beta1.MachineNetwork) {
	at := metav1.NewTime(t)
	n := t.Unix()
	speed := int32(10000)
	disks := []hearthrackv1beta1.ObservedDisk{
		{Path: "/dev/sda", SerialNumber: "S1", SizeGB: 960, Occupancy: occupancy,
			SMART: &hearthrackv1beta1.DiskSMART{ReadAt: &metav1.Time{Time: time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC)}}},
	}
	local := &hearthrackv1beta1.LocalStorage{
		ZFS: hearthrackv1beta1.ZFSStatus{State: hearthrackv1beta1.StackPresent, ReadAt: &at,
			Pools:    []hearthrackv1beta1.ZPool{{Name: "tank", Health: "ONLINE", SizeBytes: 1 << 40, AllocatedBytes: n, FreeBytes: 1<<40 - n}},
			Datasets: []hearthrackv1beta1.ZFSDataset{{Name: "tank/a", UsedBytes: n, AvailBytes: 1<<40 - n, ReferBytes: n}}},
		MD:  hearthrackv1beta1.MDStatus{State: hearthrackv1beta1.StackAbsent, ReadAt: &at},
		LVM: hearthrackv1beta1.LVMStatus{State: hearthrackv1beta1.StackPresent, ReadAt: &at, LVs: []hearthrackv1beta1.LVMLogicalVolume{{Name: "thin", VG: "vg", DataPercent: fmt.Sprint(n % 100)}}},
	}
	traffic := &hearthrackv1beta1.LinkTraffic{HistorySeconds: int32(n % 900), RxBytesPerSecond: n, TxBytesPerSecond: n / 2}
	network := &hearthrackv1beta1.MachineNetwork{ObservedAt: &at,
		Interfaces: []hearthrackv1beta1.NetworkInterface{{Name: "eno1", OperState: "up", SpeedMbps: &speed, RxDropped: n, Traffic: traffic}},
		Bonds:      []hearthrackv1beta1.NetworkBond{{Name: "bond0", MIIStatus: "up", Traffic: traffic.DeepCopy()}},
	}
	return disks, local, network
}

func TestOwnMachineWritesWhatChangedPlusAHeartbeat(t *testing.T) {
	var patches int
	c := fake.NewClientBuilder().
		WithScheme(newDiskStatusScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthMachine{}).
		WithObjects(machineFor("m1", "node-1")).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, p client.Patch, o ...client.SubResourcePatchOption) error {
				patches++
				return c.SubResource(sub).Patch(ctx, obj, p, o...)
			},
		}).
		Build()
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	now := start
	own := &OwnMachine{Client: c, Node: "node-1", Now: func() time.Time { return now }}
	publish := func(at time.Duration, occupancy string) {
		t.Helper()
		now = start.Add(at)
		disks, local, network := read(now, occupancy)
		if err := own.PublishStorage(context.Background(), disks, local, network); err != nil {
			t.Fatal(err)
		}
	}
	observed := func() (time.Time, string) {
		t.Helper()
		var m hearthrackv1beta1.HearthMachine
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "m1"}, &m); err != nil {
			t.Fatal(err)
		}
		return m.Status.Storage.ObservedAt.Time, m.Status.Storage.Observed[0].Occupancy
	}

	publish(0, "free")
	if patches != 1 {
		t.Fatalf("first report: %d patches, want 1", patches)
	}
	// The next tick, late by tick jitter, reads only moving counters: no write.
	publish(30*time.Second+12*time.Second, "free")
	if patches != 1 {
		t.Fatalf("an unchanged report was written (%d patches)", patches)
	}
	// The heartbeat: the tick after that rewrites it, with its new date.
	publish(60*time.Second, "free")
	if at, _ := observed(); patches != 2 || !at.Equal(start.Add(60*time.Second)) {
		t.Fatalf("heartbeat: %d patches, observedAt %s, want 2 and the new read's date", patches, at)
	}
	// A change that matters is written on the tick it happens, heartbeat or not.
	publish(90*time.Second, "ceph")
	if at, occ := observed(); patches != 3 || occ != "ceph" || !at.Equal(start.Add(90*time.Second)) {
		t.Fatalf("change: %d patches, occupancy %q at %s, want it written at once", patches, occ, at)
	}
	// Over many unchanged ticks, observedAt never ages past the heartbeat plus a tick.
	for i := 4; i < 40; i++ {
		publish(time.Duration(i)*30*time.Second, "ceph")
		if at, _ := observed(); now.Sub(at) > storage.AgentRepublishAfter+30*time.Second {
			t.Fatalf("at tick %d observedAt is %s old", i, now.Sub(at))
		}
	}
	if patches > 3+20 {
		t.Fatalf("%d patches over 36 unchanged ticks, want at most one in two", patches-3)
	}
}
