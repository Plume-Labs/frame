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
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

func placementEntry(t string, prev *hearthrackv1beta1.CephPlacement) *hearthrackv1beta1.HearthStorage {
	return &hearthrackv1beta1.HearthStorage{
		Spec:   hearthrackv1beta1.HearthStorageSpec{Type: t},
		Status: hearthrackv1beta1.HearthStorageStatus{CephPlacement: prev},
	}
}

// After a manager restart the reader has no last good read in memory; a
// failed read must not blank the weights the status already holds.
func TestReconcilePlacementKeepsKnownListsOnAFailedRead(t *testing.T) {
	at := metav1.Now()
	prev := &hearthrackv1beta1.CephPlacement{
		State: "Collected", CollectedAt: &at,
		OSDs: []hearthrackv1beta1.CephOSDWeight{{ID: 3, CrushWeight: "1.0900"}},
	}
	r := &HearthStorageReconciler{CephPlacement: func(context.Context) *hearthrackv1beta1.CephPlacement {
		return &hearthrackv1beta1.CephPlacement{State: "Error", Message: "dashboard login: HTTP 401"}
	}}
	fs := placementEntry("ceph-rbd", prev)
	r.reconcilePlacement(context.Background(), fs)
	got := fs.Status.CephPlacement
	if got.State != "Error" || len(got.OSDs) != 1 || got.CollectedAt != &at || got.Message == "" {
		t.Fatalf("placement = %+v", got)
	}
}

// A refused account keeps the known lists too; a removed account does not.
func TestReconcilePlacementAuthRefusedKeepsNotConfiguredClears(t *testing.T) {
	at := metav1.Now()
	prev := &hearthrackv1beta1.CephPlacement{State: "Collected", CollectedAt: &at, OSDs: []hearthrackv1beta1.CephOSDWeight{{ID: 3, CrushWeight: "1.0900"}}}
	for state, keep := range map[string]bool{"AuthRefused": true, "NotConfigured": false} {
		r := &HearthStorageReconciler{CephPlacement: func(context.Context) *hearthrackv1beta1.CephPlacement {
			return &hearthrackv1beta1.CephPlacement{State: state}
		}}
		fs := placementEntry("ceph-rbd", prev.DeepCopy())
		r.reconcilePlacement(context.Background(), fs)
		if got := len(fs.Status.CephPlacement.OSDs) == 1; got != keep {
			t.Errorf("%s: lists kept = %v, want %v", state, got, keep)
		}
	}
}

func TestReconcilePlacementOnlyForCephEntries(t *testing.T) {
	called := false
	r := &HearthStorageReconciler{CephPlacement: func(context.Context) *hearthrackv1beta1.CephPlacement {
		called = true
		return &hearthrackv1beta1.CephPlacement{State: "Collected"}
	}}
	fs := placementEntry("local-path", nil)
	r.reconcilePlacement(context.Background(), fs)
	if called || fs.Status.CephPlacement != nil {
		t.Fatal("a local-path entry read the Ceph dashboard")
	}
}
