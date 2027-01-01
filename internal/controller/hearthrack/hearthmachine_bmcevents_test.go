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
	"fmt"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"golang.org/x/time/rate"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/redfish"
)

var bmcT0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func logAt(id, sev string, minutes int) redfish.LogEntry {
	return redfish.LogEntry{ID: id, Severity: sev, Message: "entry " + id, Created: bmcT0.Add(time.Duration(minutes) * time.Minute)}
}

// persisted is what status.eventLog holds after a probe that read entries.
func persisted(entries ...redfish.LogEntry) []hearthrackv1beta1.EventLogEntry {
	return mapEventLog(entries)
}

func ids(entries []redfish.LogEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.ID)
	}
	return out
}

func TestNewBMCLogEntriesReportsOnlyUnseenWarningAndCritical(t *testing.T) {
	prev := persisted(logAt("2", "Warning", 2), logAt("1", "Critical", 1))
	next := []redfish.LogEntry{logAt("5", "OK", 5), logAt("4", "Critical", 4), logAt("3", "Warning", 3), logAt("2", "Warning", 2), logAt("1", "Critical", 1)}
	got := ids(newBMCLogEntries(prev, next))
	if strings.Join(got, ",") != "4,3" {
		t.Fatalf("got %v, want the unseen Warning/Critical entries 4,3 newest first", got)
	}
	if n := len(newBMCLogEntries(persisted(next...), next)); n != 0 {
		t.Fatalf("the same log read twice reported %d entries, want 0", n)
	}
}

func TestNewBMCLogEntriesIgnoresOlderEntriesThatSlideBackIn(t *testing.T) {
	// An entry older than everything already reported was never news.
	prev := persisted(logAt("10", "Warning", 10))
	next := []redfish.LogEntry{logAt("10", "Warning", 10), logAt("9", "Critical", 9)}
	if got := newBMCLogEntries(prev, next); len(got) != 0 {
		t.Fatalf("got %v, want nothing", ids(got))
	}
}

func TestNewBMCLogEntriesAfterAClearReusesIDs(t *testing.T) {
	// A cleared log restarts its IDs: same ID, later time, is a new entry.
	prev := persisted(logAt("1", "Warning", 1))
	next := []redfish.LogEntry{logAt("1", "Critical", 30)}
	if got := ids(newBMCLogEntries(prev, next)); len(got) != 1 {
		t.Fatalf("got %v, want the reused ID reported once", got)
	}
	// An empty baseline (log cleared, then probed) reports what follows.
	if got := newBMCLogEntries(nil, next); len(got) != 1 {
		t.Fatalf("got %v after an empty baseline, want 1", ids(got))
	}
}

func TestBMCEventMessageRedactsKnownSerials(t *testing.T) {
	inv := &redfish.Inventory{SerialNumber: "CHASSIS-PLACEHOLDER", Drives: []redfish.Drive{{SerialNumber: "DRIVE-PLACEHOLDER"}, {SerialNumber: "x"}}}
	e := redfish.LogEntry{Message: "Drive DRIVE-PLACEHOLDER failed in CHASSIS-PLACEHOLDER (bay x)", Created: bmcT0}
	msg := bmcEventMessage(e, inv)
	if strings.Contains(msg, "PLACEHOLDER") {
		t.Fatalf("serial left in %q", msg)
	}
	if !strings.HasPrefix(msg, bmcT0.Format(time.RFC3339)) || !strings.Contains(msg, "(bay x)") {
		t.Fatalf("%q lost its BMC timestamp or its text", msg)
	}
	long := redfish.LogEntry{Message: strings.Repeat("é", 2*eventLogMessageMaxLength), Created: bmcT0}
	if n := len([]rune(bmcEventMessage(long, inv))); n > eventLogMessageMaxLength {
		t.Fatalf("message is %d runes, want at most %d", n, eventLogMessageMaxLength)
	}
}

func TestBMCEventReasonCarriesSeverity(t *testing.T) {
	if bmcEventReason("Critical") != reasonBMCCritical || bmcEventReason("Warning") != reasonBMCWarning {
		t.Fatal("severity not carried by the reason")
	}
}

func TestEmitBMCEventsBoundsPerMachineAndClusterWide(t *testing.T) {
	rec := record.NewFakeRecorder(64)
	// A budget of 7 that does not refill within the test.
	r := &HearthMachineReconciler{Recorder: rec, bmcEvents: rate.NewLimiter(rate.Every(time.Hour), 7)}
	burst := make([]redfish.LogEntry, 0, 8)
	for i := 8; i > 0; i-- {
		burst = append(burst, logAt(fmt.Sprint(i), "Warning", i))
	}
	inv := &redfish.Inventory{}
	machine := func(name string) *hearthrackv1beta1.HearthMachine {
		return &hearthrackv1beta1.HearthMachine{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
	}
	if skipped := r.emitBMCEvents(machine("a"), burst, inv); skipped != len(burst)-maxBMCEventsPerProbe {
		t.Fatalf("machine a skipped %d, want the per-machine cap to hold", skipped)
	}
	r.emitBMCEvents(machine("b"), burst, inv)
	r.emitBMCEvents(machine("c"), burst, inv)
	if n := len(drain(rec)); n != 7 {
		t.Fatalf("%d Events across three machines, want the cluster-wide budget of 7", n)
	}
}

func TestEmitBMCEventsKeepsCriticalOverNewerWarnings(t *testing.T) {
	rec := record.NewFakeRecorder(64)
	r := &HearthMachineReconciler{Recorder: rec}
	entries := make([]redfish.LogEntry, 0, maxBMCEventsPerProbe+1)
	for i := maxBMCEventsPerProbe + 1; i > 1; i-- {
		entries = append(entries, logAt(fmt.Sprint(i), "Warning", i))
	}
	entries = append(entries, logAt("1", "Critical", 1))
	r.emitBMCEvents(&hearthrackv1beta1.HearthMachine{}, entries, &redfish.Inventory{})
	if got := bmcReasons(drain(rec)); len(got) != maxBMCEventsPerProbe || !strings.Contains(got[0], reasonBMCCritical) {
		t.Fatalf("got %v, want the Critical entry kept despite the cap", got)
	}
}

// drain returns every Event the fake recorder holds.
func drain(rec *record.FakeRecorder) []string {
	var out []string
	for {
		select {
		case e := <-rec.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func bmcReasons(events []string) []string {
	var out []string
	for _, e := range events {
		if strings.Contains(e, reasonBMCWarning) || strings.Contains(e, reasonBMCCritical) {
			out = append(out, e)
		}
	}
	return out
}

var _ = Describe("HearthMachine controller — BMC log Events", func() {
	It("reports each new Warning/Critical entry once, across probes and a restart", func() {
		name := "fm-bmc-events"
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-creds", Namespace: "default"},
			StringData: map[string]string{"username": "admin", "password": "secret"},
		})).To(Succeed())
		Expect(k8sClient.Create(ctx, &hearthrackv1beta1.HearthMachine{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: hearthrackv1beta1.HearthMachineSpec{BMC: hearthrackv1beta1.BMCSpec{
				Address: "192.0.2.61", CredentialsRef: name + "-creds",
				TLS: hearthrackv1beta1.BMCTLSSpec{InsecureSkipVerify: true},
			}},
		})).To(Succeed())

		fake := &fakeRedfish{snapshot: &redfish.Snapshot{
			PowerState: "On", SensorsTrustworthy: true,
			Log: []redfish.LogEntry{logAt("2", "Critical", 2), logAt("1", "Warning", 1)},
		}}
		newReconciler := func(rec *record.FakeRecorder) *HearthMachineReconciler {
			return &HearthMachineReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: rec,
				NewClient: func(context.Context, client.Client, string, hearthrackv1beta1.BMCSpec) (redfish.Client, error) {
					return fake, nil
				},
			}
		}
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: "default"}}
		probe := func(r *HearthMachineReconciler, rec *record.FakeRecorder) []string {
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			return bmcReasons(drain(rec))
		}

		rec := record.NewFakeRecorder(64)
		r := newReconciler(rec)
		Expect(probe(r, rec)).To(BeEmpty(), "the backlog at first observation is not news")
		Expect(probe(r, rec)).To(BeEmpty(), "an unchanged log is not news")

		fake.snapshot.Log = append([]redfish.LogEntry{logAt("4", "OK", 4), logAt("3", "Critical", 3)}, fake.snapshot.Log...)
		got := probe(r, rec)
		Expect(got).To(HaveLen(1))
		Expect(got[0]).To(HavePrefix("Warning " + reasonBMCCritical))

		restarted := record.NewFakeRecorder(64)
		Expect(probe(newReconciler(restarted), restarted)).To(BeEmpty(), "a restart does not replay what status already holds")

		// A reading that may come from the oldest page reports nothing.
		fake.snapshot.Log = append([]redfish.LogEntry{logAt("5", "Warning", 5)}, fake.snapshot.Log...)
		fake.snapshot.LogPossiblyStale = true
		Expect(probe(r, rec)).To(BeEmpty())
		// Nor does the first good reading after it: the baseline was stale.
		fake.snapshot.LogPossiblyStale = false
		fake.snapshot.Log = append([]redfish.LogEntry{logAt("6", "Warning", 6)}, fake.snapshot.Log...)
		Expect(probe(r, rec)).To(BeEmpty())

		// A log that cannot be read (404) does not reset the baseline.
		full := fake.snapshot.Log
		fake.snapshot.Log, fake.snapshot.LogUnavailable = nil, true
		Expect(probe(r, rec)).To(BeEmpty())
		fake.snapshot.Log, fake.snapshot.LogUnavailable = full, false
		Expect(probe(r, rec)).To(BeEmpty(), "old faults are not replayed")

		// A log really cleared reads as empty; what comes next is news.
		fake.snapshot.Log = nil
		Expect(probe(r, rec)).To(BeEmpty())
		fake.snapshot.Log = []redfish.LogEntry{logAt("1", "Critical", 7)}
		Expect(probe(r, rec)).To(HaveLen(1))

		var burst []redfish.LogEntry
		for i := 20; i > 10; i-- {
			burst = append(burst, logAt(fmt.Sprint(i), "Warning", i))
		}
		fake.snapshot.Log = append(burst, fake.snapshot.Log...)
		Expect(probe(r, rec)).To(HaveLen(maxBMCEventsPerProbe), "a burst is capped per probe")
	})
})
