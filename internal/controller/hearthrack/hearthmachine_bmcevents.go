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
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"golang.org/x/time/rate"
	corev1 "k8s.io/api/core/v1"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/redfish"
)

// Kubernetes Event reasons for a new Warning or Critical entry in the BMC's
// own event log (iLO IML). An Event's type is only Normal or Warning, so the
// BMC severity travels in the reason; the console keys its label on these.
const (
	reasonBMCWarning  = "BMCWarning"
	reasonBMCCritical = "BMCCritical"
	severityCritical  = "Critical"
)

// maxBMCEventsPerProbe bounds how many Events one probe can emit, so a burst
// in the log (a POST full of errors, a log that reappears after a stale
// page) cannot flood the cluster's event stream. The newest win; the full
// list stays in status.eventLog.
const maxBMCEventsPerProbe = 5

// The cluster-wide budget of BMC log Events: a burst of bmcEventsBurst, then
// one per bmcEventsEvery. A fault shared by many machines at once (a power
// cut, a firmware push) must not turn hundreds of HearthMachines into
// thousands of Events; what the budget drops is still in each machine's
// status.eventLog. Kubernetes' own per-object spam filter still applies
// under it.
const (
	bmcEventsBurst = 50
	bmcEventsEvery = 6 * time.Second
)

// emitBMCEvents records entries as Warning Events on fm, at most
// maxBMCEventsPerProbe of them and only while the cluster-wide budget lasts.
// It returns how many it skipped.
func (r *HearthMachineReconciler) emitBMCEvents(fm *hearthrackv1beta1.HearthMachine, entries []redfish.LogEntry, inv *redfish.Inventory) int {
	r.bmcEventsOnce.Do(func() {
		if r.bmcEvents == nil {
			r.bmcEvents = rate.NewLimiter(rate.Every(bmcEventsEvery), bmcEventsBurst)
		}
	})
	// Critical first: what a cap drops is not reported later, the baseline moves on.
	entries = slices.Clone(entries)
	rank := func(e redfish.LogEntry) int {
		if e.Severity == severityCritical {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(entries, func(a, b redfish.LogEntry) int { return rank(a) - rank(b) })
	emitted := 0
	for _, e := range entries {
		if emitted == maxBMCEventsPerProbe || !r.bmcEvents.Allow() {
			break
		}
		r.Recorder.Event(fm, corev1.EventTypeWarning, bmcEventReason(e.Severity), bmcEventMessage(e, inv))
		emitted++
	}
	return len(entries) - emitted
}

// newBMCLogEntries returns the Warning and Critical entries of next (newest
// first, as redfish.readLog sorts it) that prev, the event log persisted in
// status by the previous probe, did not hold. The baseline is status, not
// memory, so a manager restart does not replay what was already reported.
//
// An entry is new when its identity (ID and timestamp: IDs may restart after
// the log is cleared) is not in prev and it is not older than prev's newest
// entry, which keeps an entry that merely slid back into the 25 retained
// ones from being reported a second time. Timestamps are compared at second
// precision, the precision metav1.Time keeps in status.
func newBMCLogEntries(prev []hearthrackv1beta1.EventLogEntry, next []redfish.LogEntry) []redfish.LogEntry {
	seen := make(map[string]bool, len(prev))
	newest := int64(math.MinInt64)
	for _, p := range prev {
		seen[logEntryKey(p.ID, p.Created.Time)] = true
		newest = max(newest, p.Created.Unix())
	}
	var out []redfish.LogEntry
	for _, e := range next {
		if e.Severity != "Warning" && e.Severity != severityCritical {
			continue
		}
		if e.Created.Unix() < newest || seen[logEntryKey(e.ID, e.Created)] {
			continue
		}
		out = append(out, e)
	}
	return out
}

func logEntryKey(id string, created time.Time) string {
	return fmt.Sprintf("%s@%d", id, created.Unix())
}

// bmcEventReason maps a BMC severity to the Event reason.
func bmcEventReason(severity string) string {
	if severity == severityCritical {
		return reasonBMCCritical
	}
	return reasonBMCWarning
}

// bmcEventMessage is the Event text: the BMC's own timestamp first (the
// Event's time is when Hearthrack saw the entry, not when it happened), then the
// message with every serial number the probe knows replaced. The console
// shows Events to anyone who can open it, and a serial is site inventory.
func bmcEventMessage(e redfish.LogEntry, inv *redfish.Inventory) string {
	msg := e.Message
	for _, s := range knownSerials(inv) {
		msg = strings.ReplaceAll(msg, s, "[serial]")
	}
	return truncateString(fmt.Sprintf("%s %s", e.Created.UTC().Format(time.RFC3339), msg), eventLogMessageMaxLength)
}

// knownSerials lists the serial numbers in the probe's inventory. Short
// values are skipped: replacing a two-character "serial" would mangle text.
// shortcut: only serials the BMC also reports in its inventory are hidden;
// a serial of a part absent from the inventory would pass through.
func knownSerials(inv *redfish.Inventory) []string {
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); len(s) >= 4 {
			out = append(out, s)
		}
	}
	add(inv.SerialNumber)
	for _, d := range inv.Drives {
		add(d.SerialNumber)
	}
	return out
}
