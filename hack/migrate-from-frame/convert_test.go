package main

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func object(kind, ns string, generation int64, spec, status map[string]any) *unstructured.Unstructured {
	o := &unstructured.Unstructured{Object: map[string]any{"spec": spec, "status": status}}
	o.SetAPIVersion("frame.plume-labs.io/v1beta1")
	o.SetKind(kind)
	o.SetName("x")
	o.SetNamespace(ns)
	o.SetUID("old-uid")
	o.SetResourceVersion("7")
	o.SetGeneration(generation)
	o.SetFinalizers([]string{"frame.plume-labs.io/finalizer"})
	return o
}

func TestCopyCarriesStatusAndDropsIdentity(t *testing.T) {
	c := converter{renamed: map[string]bool{"frame-high": true}}
	old := object("SchedulingPolicy", oldNS, 3,
		map[string]any{"priorityClass": "frame-high", "queueName": "frame-of-mine"},
		map[string]any{
			"observedGeneration": int64(3), "ownedPriorityClass": "frame-high", "ownedQueue": "frame-of-mine",
			"conditions": []any{map[string]any{"type": "Ready", "observedGeneration": int64(2)}},
		})
	old.SetAnnotations(map[string]string{"frame.plume-labs.io/note": "v", "kubectl.kubernetes.io/last-applied-configuration": "{}"})

	got, status := c.copyOf(old)
	if got.GetAPIVersion() != "hearthrack.com/v1beta1" || got.GetNamespace() != newNS || got.GetName() != "x" {
		t.Errorf("copy is %s %s/%s", got.GetAPIVersion(), got.GetNamespace(), got.GetName())
	}
	if got.GetUID() != "" || got.GetResourceVersion() != "" || len(got.GetFinalizers()) != 0 || got.Object["status"] != nil {
		t.Errorf("the copy keeps something of the old object's identity: %v", got.Object)
	}
	if want := map[string]string{"hearthrack.com/note": "v", markAnnotation: markPending, contentAnnotation: content(old)}; !reflect.DeepEqual(got.GetAnnotations(), want) {
		t.Errorf("annotations = %v, want %v", got.GetAnnotations(), want)
	}
	// A renamed class follows; a queue somebody named keeps its name.
	if want := map[string]any{"priorityClass": "hearthrack-high", "queueName": "frame-of-mine"}; !reflect.DeepEqual(got.Object["spec"], want) {
		t.Errorf("spec = %v, want %v", got.Object["spec"], want)
	}
	want := map[string]any{
		"observedGeneration": int64(1), "ownedPriorityClass": "hearthrack-high", "ownedQueue": "frame-of-mine",
		"conditions": []any{map[string]any{"type": "Ready", "observedGeneration": int64(0)}},
	}
	if !reflect.DeepEqual(status, want) {
		t.Errorf("status = %v, want %v", status, want)
	}
}

func TestReleaseLosesItsVerificationNotItsQuarantine(t *testing.T) {
	old := object("FrameRelease", oldNS, 1, nil, map[string]any{"verified": true})
	old.SetAnnotations(map[string]string{"frame.plume-labs.io/quarantined": "why"})
	old.SetLabels(map[string]string{"app.kubernetes.io/managed-by": "frame-release-sync"})
	got, status := converter{}.copyOf(old)
	if status != nil {
		t.Errorf("status = %v: only release-sync may write it", status)
	}
	if got.GetAnnotations()["hearthrack.com/quarantined"] != "why" || got.GetLabels()["app.kubernetes.io/managed-by"] != "hearthrack-release-sync" {
		t.Errorf("metadata = %v %v", got.GetAnnotations(), got.GetLabels())
	}
}

func TestAMachineIsNotPoweredByItsCopy(t *testing.T) {
	got, _ := converter{}.copyOf(object("FrameMachine", oldNS, 2, map[string]any{
		"bmc":          map[string]any{"address": "192.0.2.1"},
		"powerRequest": map[string]any{"action": "ForceOff"}, "alertRelease": map[string]any{"device": "md0"},
	}, nil))
	if want := map[string]any{"bmc": map[string]any{"address": "192.0.2.1"}}; !reflect.DeepEqual(got.Object["spec"], want) {
		t.Errorf("spec = %v, want %v", got.Object["spec"], want)
	}
}

func TestUnfinishedWorkIsRefused(t *testing.T) {
	done := []any{map[string]any{"type": "Ready", "reason": "Completed"}}
	for name, tc := range map[string]struct {
		kind, ns string
		status   map[string]any
		refused  bool
	}{
		"install without status":  {"FrameInstall", oldNS, nil, true},
		"install ready":           {"FrameInstall", oldNS, map[string]any{"phase": "Ready"}, false},
		"osd paused":              {"FrameOSDReplacement", oldNS, map[string]any{"phase": "Paused"}, true},
		"ceph flag held":          {"FrameCephAction", oldNS, map[string]any{"phase": "Active"}, true},
		"job done":                {"FrameJob", "team", map[string]any{"conditions": done}, false},
		"job without conditions":  {"FrameJob", "team", nil, true},
		"service on trial":        {"FrameService", "team", map[string]any{"rollout": map[string]any{"trying": map[string]any{"settings": "x"}, "lastGood": map[string]any{"image": "x"}}}, true},
		"service never good yet":  {"FrameService", "team", map[string]any{"rollout": map[string]any{"trying": map[string]any{"settings": "x"}}}, false},
		"service with a failure":  {"FrameService", "team", map[string]any{"rollout": map[string]any{"failed": map[string]any{"settings": "x"}}}, true},
		"service with a good one": {"FrameService", "team", map[string]any{"rollout": map[string]any{"lastGood": map[string]any{"image": "x"}}}, false},
		"service in the operator": {"FrameService", oldNS, nil, true},
		"node":                    {"FrameNode", oldNS, nil, false},
	} {
		if why := unfinished(object(tc.kind, tc.ns, 1, nil, tc.status)); (why != "") != tc.refused {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// A request copied under the new key would be acted on again, a disk wipe first of all.
func TestTwinsNeverCopyARequest(t *testing.T) {
	got := converter{}.twins(map[string]string{
		"frame.plume-labs.io/service-class":            "HIGH",
		"frame.plume-labs.io/policy-namespace":         oldNS,
		"frame.plume-labs.io/zfs-scrub-completed":      "t",
		"services.plume-labs.io/frameservice":          "db",
		"frame.plume-labs.io/disk-wipe-request":        "{}",
		"frame.plume-labs.io/tuning-approved":          "1",
		"frame.plume-labs.io/tuning-restart-requested": "t",
		"frame.plume-labs.io/zfs-scrub-requested":      "t",
		"kubernetes.io/hostname":                       "n",
	})
	want := map[string]any{
		"hearthrack.com/service-class": "HIGH", "hearthrack.com/policy-namespace": newNS,
		"hearthrack.com/zfs-scrub-completed": "t", "services.hearthrack.com/hearthservice": "db",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("twins = %v, want %v", got, want)
	}
	same := map[string]string{"frame.plume-labs.io/rack": "a", "hearthrack.com/rack": "a"}
	if again := (converter{}).twins(same); len(again) != 0 {
		t.Errorf("twins = %v for a key that has its twin", again)
	}
	// An approval left by a first try names generation 1, which every copy is at.
	left := (converter{}).twins(map[string]string{"hearthrack.com/tuning-approved": "1"})
	if v, there := left["hearthrack.com/tuning-approved"]; !there || v != nil {
		t.Errorf("twins = %v, want the approval removed", left)
	}
}
