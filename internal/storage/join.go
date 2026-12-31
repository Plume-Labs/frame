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

// Package storage joins Hearthrack's two sources of truth about a machine's
// disks. It imports nothing but the API types: the join is the argument of
// docs/superpowers/specs/2026-09-13-storage-design.md §3, and an argument
// that needs a cluster to run is an argument nobody checks.
package storage

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// Join returns every disagreement between what the BMC lists and what the
// node's kernel reports, matched on serial number.
//
// An empty BMC list is not a disagreement: a BMC that lists no drive at all
// (none read yet, or no controller it can see) says nothing about the
// node's disks, so it yields no divergence rather than one os-only per disk.
//
// An unidentified disk — one whose serial is empty on either side — is
// never matched by serial, not even against another unidentified disk. Two
// empty strings are equal in Go, so a plain map join reports agreement
// between two disks that were never identified at all. The one exception is
// suppression only: a BMC drive with no serial and a node disk the BMC does
// not list are taken for the same disk when they share a model and a size,
// and each is the only such candidate on its side. That pair then reports
// no divergence. A BMC drive reporting an unhealthy state is never
// suppressed. It asserts no identity — Join returns divergences and
// nothing else, and no caller picks a disk from them.
//
// Sizes agree within sizeTolerance: both sides truncate to decimal GB from
// differently rounded figures, so 1199 against 1200 is one disk.
//
// The result is sorted by serial then reason, so a status field does not
// churn on map iteration order.
//
// It never exceeds MaxDivergences (the CRD's MaxItems on
// status.storage.divergences): one entry too many and the apiserver rejects
// the machine's whole storage status. Past the cap the list is truncated —
// the schema's Reason enum has no value for a "N more not listed" entry, and
// changing it is not worth it for a case that needs 64 disagreeing disks.
// What survives is chosen by what matters most: bmc-only first (a disk the
// node cannot see), then mismatch, then os-only; within each, serial order.
// Every Detail is clipped to the CRD's 256 characters.
func Join(bmc []hearthrackv1beta1.DriveInfo, observed []hearthrackv1beta1.ObservedDisk) []hearthrackv1beta1.DiskDivergence {
	if len(bmc) == 0 {
		return nil
	}
	byBMC := make(map[string]hearthrackv1beta1.DriveInfo, len(bmc))
	var out []hearthrackv1beta1.DiskDivergence
	paired := pairUnidentified(bmc, observed)

	for i, d := range bmc {
		if d.SerialNumber == "" {
			if _, ok := paired[i]; ok {
				continue
			}
			out = append(out, hearthrackv1beta1.DiskDivergence{
				Reason: "bmc-only",
				Detail: fmt.Sprintf("bay %s reports no serial number, so it cannot be matched", d.Location),
			})
			continue
		}
		byBMC[d.SerialNumber] = d
	}

	pairedOS := make(map[int]bool, len(paired))
	for _, j := range paired {
		pairedOS[j] = true
	}
	seen := make(map[string]bool, len(observed))
	for j, o := range observed {
		if o.SerialNumber == "" {
			out = append(out, hearthrackv1beta1.DiskDivergence{
				Reason: "os-only",
				Detail: fmt.Sprintf("%s reports no serial number, so it cannot be matched", o.Path),
			})
			continue
		}
		seen[o.SerialNumber] = true

		b, ok := byBMC[o.SerialNumber]
		if !ok && pairedOS[j] {
			continue
		}
		if !ok {
			out = append(out, hearthrackv1beta1.DiskDivergence{
				SerialNumber: o.SerialNumber,
				Reason:       "os-only",
				Detail:       fmt.Sprintf("%s is not in the BMC's drive list", o.Path),
			})
			continue
		}
		if !sizesAgree(b.SizeGB, o.SizeGB) {
			out = append(out, hearthrackv1beta1.DiskDivergence{
				SerialNumber: o.SerialNumber,
				Reason:       "mismatch",
				Detail:       fmt.Sprintf("BMC says %d GB, node says %d GB", b.SizeGB, o.SizeGB),
			})
		}
	}

	for _, d := range bmc {
		if d.SerialNumber == "" || seen[d.SerialNumber] {
			continue
		}
		out = append(out, hearthrackv1beta1.DiskDivergence{
			SerialNumber: d.SerialNumber,
			Reason:       "bmc-only",
			Detail:       fmt.Sprintf("bay %s: the BMC lists it, the node's kernel does not", d.Location),
		})
	}

	for i := range out {
		out[i].Detail = clipRunes(out[i].Detail, maxDetailLen)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SerialNumber != out[j].SerialNumber {
			return out[i].SerialNumber < out[j].SerialNumber
		}
		return out[i].Reason < out[j].Reason
	})
	if len(out) <= MaxDivergences {
		return out
	}
	kept := make([]hearthrackv1beta1.DiskDivergence, 0, MaxDivergences)
	for _, reason := range []string{"bmc-only", "mismatch", "os-only"} {
		for _, d := range out {
			if d.Reason == reason && len(kept) < MaxDivergences {
				kept = append(kept, d)
			}
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].SerialNumber != kept[j].SerialNumber {
			return kept[i].SerialNumber < kept[j].SerialNumber
		}
		return kept[i].Reason < kept[j].Reason
	})
	return kept
}

// pairUnidentified maps the index of a serial-less BMC drive to the index of
// the one node disk it stands for: a disk with a serial the BMC does not
// list, the same model (case and surrounding space aside) and a size within
// tolerance. A pair is kept only when each is the other's sole candidate —
// two identical disks on either side are never guessed between. A blank
// model or a zero size matches nothing. An unhealthy BMC drive still counts
// as a rival candidate but is never paired itself.
func pairUnidentified(bmc []hearthrackv1beta1.DriveInfo, observed []hearthrackv1beta1.ObservedDisk) map[int]int {
	listed := make(map[string]bool, len(bmc))
	for _, d := range bmc {
		if d.SerialNumber != "" {
			listed[d.SerialNumber] = true
		}
	}
	same := func(b hearthrackv1beta1.DriveInfo, o hearthrackv1beta1.ObservedDisk) bool {
		bm, om := strings.TrimSpace(b.Model), strings.TrimSpace(o.Model)
		return b.SerialNumber == "" && bm != "" && strings.EqualFold(bm, om) &&
			b.SizeGB > 0 && o.SizeGB > 0 && sizesAgree(b.SizeGB, o.SizeGB) &&
			o.SerialNumber != "" && !listed[o.SerialNumber]
	}
	pairs := map[int]int{}
	for i, b := range bmc {
		match, n := -1, 0
		for j, o := range observed {
			if same(b, o) {
				match, n = j, n+1
			}
		}
		if n != 1 {
			continue
		}
		back := 0
		for _, b2 := range bmc {
			if same(b2, observed[match]) {
				back++
			}
		}
		if back == 1 && healthy(b) {
			pairs[i] = match
		}
	}
	return pairs
}

// healthy is Health OK with no status reason but "None". An unreported
// health is not OK.
func healthy(d hearthrackv1beta1.DriveInfo) bool {
	return strings.EqualFold(d.Health, "OK") && !slices.ContainsFunc(d.StatusReasons, func(r string) bool {
		return r != "" && r != "None"
	})
}

// sizesAgree tolerates the rounding between the BMC's figure and the
// kernel's: 1 GB, or 1% of the larger, whichever is more. A GB/GiB
// confusion (about 7%) or a different disk size stays a mismatch.
func sizesAgree(a, b int32) bool {
	diff, larger := int64(a)-int64(b), max(int64(a), int64(b))
	if diff < 0 {
		diff = -diff
	}
	return diff <= max(1, larger/100)
}

// MaxDivergences mirrors the MaxItems marker on MachineStorage.Divergences.
const MaxDivergences = 64

// maxDetailLen mirrors the MaxLength marker on DiskDivergence.Detail.
const maxDetailLen = 256

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
