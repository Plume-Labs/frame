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
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	framev1beta1 "github.com/Plume-Labs/frame/api/frame/v1beta1"
)

// These are plain Go tests, not Ginkgo, and use a fake client rather than
// envtest's k8sClient — the real cross-writer race that matters for this
// function is proved against a real API server in
// internal/controller/frame/framemachine_controller_test.go (see that
// file's "l'agent ecrit ses disques sans effacer l'inventaire BMC" and
// "refuse d'ecrire quand aucune FrameMachine ne nomme ce noeud" specs). What
// belongs here is the logic a fake client can exercise honestly: which
// machine gets picked, and what happens when none does.
func newDiskStatusScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := clientgoscheme.Scheme
	if err := framev1beta1.AddToScheme(s); err != nil {
		t.Fatalf("registering scheme: %v", err)
	}
	return s
}

func TestPatchObservedDisksErrorsWhenNoMachineClaimsTheNode(t *testing.T) {
	c := fake.NewClientBuilder().
		WithScheme(newDiskStatusScheme(t)).
		WithStatusSubresource(&framev1beta1.FrameMachine{}).
		Build()

	err := PatchObservedDisks(context.Background(), c, "node-nobody-claims",
		[]framev1beta1.ObservedDisk{{Path: "/dev/sda", SerialNumber: "X1", SizeGB: 1, Occupancy: "free"}})
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "no FrameMachine") {
		t.Errorf("error = %q, want it to mention no FrameMachine", err.Error())
	}
}

func TestPatchObservedDisksWritesStorageOnTheClaimingMachine(t *testing.T) {
	m := &framev1beta1.FrameMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"},
		Spec: framev1beta1.FrameMachineSpec{
			BMC:     framev1beta1.BMCSpec{Address: "192.0.2.60", CredentialsRef: "m1-creds", TLS: framev1beta1.BMCTLSSpec{InsecureSkipVerify: true}},
			NodeRef: "node-1",
		},
	}
	other := &framev1beta1.FrameMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m2", Namespace: "default"},
		Spec: framev1beta1.FrameMachineSpec{
			BMC:     framev1beta1.BMCSpec{Address: "192.0.2.61", CredentialsRef: "m2-creds", TLS: framev1beta1.BMCTLSSpec{InsecureSkipVerify: true}},
			NodeRef: "node-2",
		},
	}
	c := fake.NewClientBuilder().
		WithScheme(newDiskStatusScheme(t)).
		WithStatusSubresource(&framev1beta1.FrameMachine{}).
		WithObjects(m, other).
		Build()

	disks := []framev1beta1.ObservedDisk{{Path: "/dev/sdc", SerialNumber: "HDDTST01", SizeGB: 1200, Occupancy: "free"}}
	if err := PatchObservedDisks(context.Background(), c, "node-1", disks); err != nil {
		t.Fatalf("PatchObservedDisks: %v", err)
	}

	var got framev1beta1.FrameMachine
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

	var untouched framev1beta1.FrameMachine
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
	m := &framev1beta1.FrameMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"},
		Spec: framev1beta1.FrameMachineSpec{
			BMC:     framev1beta1.BMCSpec{Address: "192.0.2.10", CredentialsRef: "m1-creds"},
			NodeRef: "node-1",
		},
	}
	c := fake.NewClientBuilder().WithScheme(newDiskStatusScheme(t)).WithStatusSubresource(&framev1beta1.FrameMachine{}).WithObjects(m).Build()
	local := &framev1beta1.LocalStorage{MD: framev1beta1.MDStatus{State: framev1beta1.StackPresent, Arrays: []framev1beta1.MDArray{{Name: "md0"}}}}
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, local, nil); err != nil {
		t.Fatal(err)
	}
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var got framev1beta1.FrameMachine
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(m), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Storage.Local == nil || len(got.Status.Storage.Local.MD.Arrays) != 1 {
		t.Fatalf("local = %+v, want the previous stacks kept", got.Status.Storage.Local)
	}
}

func TestStorageAndNetworkShareOnePatch(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := framev1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	fm := &framev1beta1.FrameMachine{ObjectMeta: metav1.ObjectMeta{Name: "m", Namespace: "d"}, Spec: framev1beta1.FrameMachineSpec{NodeRef: "node-1"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fm).WithStatusSubresource(fm).Build()
	net := &framev1beta1.MachineNetwork{Interfaces: []framev1beta1.NetworkInterface{{Name: "eno1"}}}
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, nil, net); err != nil {
		t.Fatal(err)
	}
	// A cycle that read nothing keeps the last report.
	if err := PatchObservedStorage(context.Background(), c, "node-1", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var got framev1beta1.FrameMachine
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
		WithStatusSubresource(&framev1beta1.FrameMachine{}).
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

func machineFor(name, node string) *framev1beta1.FrameMachine {
	return &framev1beta1.FrameMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       framev1beta1.FrameMachineSpec{BMC: framev1beta1.BMCSpec{Address: "192.0.2.70", CredentialsRef: name}, NodeRef: node},
	}
}

func TestOwnMachineListsOnceThenReadsByName(t *testing.T) {
	c, lists, gets := countingClient(t, machineFor("m1", "node-1"), machineFor("m2", "node-2"))
	own := &OwnMachine{Client: c, Node: "node-1"}
	for i := range 20 {
		disks := []framev1beta1.ObservedDisk{{Path: "/dev/sda", SerialNumber: "S", SizeGB: int32(i + 1)}}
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
	var m1 framev1beta1.FrameMachine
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
	if err := own.PublishStorage(ctx, []framev1beta1.ObservedDisk{{Path: "/dev/sdb", SerialNumber: "NEW"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var m3 framev1beta1.FrameMachine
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
	for range 10 { // 10 ticks of 30 s: inside one relist period
		if err := own.PublishStorage(context.Background(), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "no FrameMachine") {
			t.Fatalf("err = %v, want no FrameMachine", err)
		}
		now = now.Add(30 * time.Second)
	}
	if *lists != 1 {
		t.Fatalf("%d lists in 5 minutes on an unclaimed node, want 1", *lists)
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
