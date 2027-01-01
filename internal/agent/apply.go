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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// Apply writes node-local state under root (normally "/", or a fixture tree
// in tests) so it matches spec, and reports whether anything it changed
// needs a unit restart to take effect. Apply never restarts anything itself
// — restarting k3s or the kubelet from the pod that is itself owned by that
// unit would kill the caller (see the design doc's "Restarting a node from a
// pod kills the caller"). It only writes state and answers the question; the
// controller decides when a restart is safe to schedule (Task 5/6).
const (
	// ksmDropInDir and ksmDropInFile locate the systemd drop-in that flips
	// MemoryKSM= on whichever unit owns containerd on this node. This is the
	// half of KSM that actually merges anything: PR_SET_MEMORY_MERGE has to
	// be set on the process before it forks, so it has to live on the unit,
	// not be poked at from outside. Writing it is not enough on its own —
	// systemd only picks it up on the unit's next start, which is exactly
	// why Apply reports needsRestart rather than letting a caller assume it
	// is already live.
	//
	// The unit itself is not hardcoded: workers run k3s-agent.service and
	// the control-plane server runs k3s.service, and on the live cluster the
	// server delivered most of KSM's benefit (109 of ~166 MB saved).
	// Hardcoding either one silently skips the other kind of node — see
	// DetectKSMUnit, which picks the active one; Apply's caller passes it in.
	ksmDropInDir  = "etc/systemd/system/%s.service.d"
	ksmDropInFile = "10-ksm.conf"

	// ksmRunPath, ksmPagesToScanPath, ksmSleepMillisecsPath and
	// ksmMergeAcrossNodesPath are the KSM scanner knobs under sysfs. Unlike
	// the drop-in, the kernel applies every one of these live: no restart
	// needed, and demanding one would cordon and drain a node for nothing.
	ksmRunPath              = "sys/kernel/mm/ksm/run"
	ksmPagesToScanPath      = "sys/kernel/mm/ksm/pages_to_scan"
	ksmSleepMillisecsPath   = "sys/kernel/mm/ksm/sleep_millisecs"
	ksmMergeAcrossNodesPath = "sys/kernel/mm/ksm/merge_across_nodes"

	// There is deliberately no cpu-manager policy here. An earlier revision
	// wrote a cache file under /run and deleted kubelet's cpu_manager_state,
	// and nothing anywhere wrote the kubelet configuration that actually
	// selects the policy — so the change the controller cordoned, drained and
	// restarted a node for was never made, and the node then sat Drifted
	// forever. Applying it for real means writing k3s's kubelet configuration,
	// which is its own task; see the design doc's Scope section.

	// migProfileCachePath records the MIG profile Apply was asked for.
	// Applying it as the node label the NVIDIA GPU operator watches needs a
	// Kubernetes client and this node's identity, neither of which Apply's
	// root-parameterized signature carries — deliberately, so it stays
	// testable without a real node or cluster (see the package doc). Apply's
	// job here is to record the desired value; the agent's Kubernetes-facing
	// loop reads it back with RecordedMIGProfile and writes the label (see
	// setNodeState in cmd/agent/main.go).
	migProfileCachePath = "run/hearthrack-agent/mig-profile"
)

// Apply writes spec's node-local settings under root and reports whether any
// of them need a unit restart to take effect. unit is the one DetectKSMUnit
// found ("" if none); the KSM drop-in lands on it, so it must be the same
// unit the caller restarts and reports. A file that does not need to
// change is left untouched, and any node-only default (an unset optional
// field) is intentionally not restated — see NodeTuningSpec's field docs for
// why nil/empty means "untouched", not "off" or "reset to zero".
//
// run is how Apply reaches the node's own system (tuned lives there, not in
// this container — see applyTunedProfile). It is injected rather than assumed
// so tests never exec anything, and so the production caller can be explicit
// about running on the host.
//
// The settings are applied cheapest-and-most-independent first, and MIG —
// which is a single file write that cannot fail for any reason another
// setting caused — goes first of all. Ordering is not cosmetic here: any
// setting that returns an error ends the call, so a setting placed after a
// failing one is silently not applied. Losing the MIG label because tuned
// could not reach the node would strand a GPU node on the wrong profile with
// nothing in the error to say so.
func Apply(root, unit string, spec hearthrackv1beta1.NodeTuningSpec, run CommandRunner) (needsRestart bool, err error) {
	if spec.MIGProfile != "" {
		if err := recordMIGProfile(root, spec.MIGProfile); err != nil {
			return false, err
		}
	}

	if spec.KSM != nil {
		changed, err := applyKSM(root, unit, spec.KSM)
		if err != nil {
			return false, err
		}
		if changed {
			needsRestart = true
		}
	}

	if spec.TunedProfile != "" {
		if err := applyTunedProfile(root, spec.TunedProfile, run); err != nil {
			return false, err
		}
	}

	return needsRestart, nil
}

// applyKSM writes the MemoryKSM= drop-in (restart-gated) and the sysfs
// scanner knobs (live) for ksm. It reports changed=true only for the
// drop-in: the scanner knobs never gate a restart, per the package doc.
func applyKSM(root, unit string, ksm *hearthrackv1beta1.KSMSpec) (changed bool, err error) {
	if unit == "" {
		return false, errors.New("applying KSM: no active k3s or k3s-agent unit detected on this node")
	}
	// Belt and braces: the caller gets unit from DetectKSMUnit, which can only
	// ever return one of ksmUnitCandidates, both of which are already on the
	// allowlist, but the drop-in path is about to be built from this value,
	// and this is the whole security boundary described in restartableUnits'
	// doc — check it again here rather than trust the caller.
	if !IsRestartable(unit) {
		return false, fmt.Errorf("applying KSM: detected unit %q is not on the restart allowlist", unit)
	}

	dropInPath := filepath.Join(root, fmt.Sprintf(ksmDropInDir, unit), ksmDropInFile)
	changed, err = writeFileIfChanged(dropInPath, ksmDropInContent(ksm.Enabled))
	if err != nil {
		return false, fmt.Errorf("writing KSM drop-in: %w", err)
	}

	// Scanner knobs apply live. Each is written independently and tolerates
	// a refusal: the kernel returns EBUSY on merge_across_nodes once any
	// page is already merged, and a writer that treated that as fatal would
	// fail on every apply cycle after the first — this was observed for
	// real on the live cluster by the ksm-tuner DaemonSet this design
	// replaces, which hit exactly this and tolerated it the same way (its
	// manifest was deploy/kubernetes/base/ksm-tuner/daemonset.yaml, removed
	// when this agent took over).
	writeSysfsKnobTolerant(filepath.Join(root, ksmRunPath), boolKnob(ksm.Enabled))
	if ksm.PagesToScan != nil {
		writeSysfsKnobTolerant(filepath.Join(root, ksmPagesToScanPath), strconv.Itoa(int(*ksm.PagesToScan)))
	}
	if ksm.SleepMillisecs != nil {
		writeSysfsKnobTolerant(filepath.Join(root, ksmSleepMillisecsPath), strconv.Itoa(int(*ksm.SleepMillisecs)))
	}
	if ksm.MergeAcrossNodes != nil {
		writeSysfsKnobTolerant(filepath.Join(root, ksmMergeAcrossNodesPath), boolKnob(*ksm.MergeAcrossNodes))
	}

	return changed, nil
}

// ksmDropInContent renders the systemd drop-in content for the given
// Enabled value. Byte-exact with what the ksm-tuner DaemonSet this design
// replaces wrote, and with what this package's tests write as a fixture —
// so an agent taking over from ksm-tuner on a live node rewrites nothing and
// demands no restart for a drop-in that is already correct.
func ksmDropInContent(enabled bool) string {
	value := "no"
	if enabled {
		value = "yes"
	}
	return fmt.Sprintf("[Service]\nMemoryKSM=%s\n", value)
}

// ksmUnitCandidates lists the systemd unit base names (without ".service")
// that might own containerd on a node, in the order DetectKSMUnit prefers
// them if — improbably — both are active on the same node. Workers run
// k3s-agent; the control-plane server runs k3s. Both are on restartableUnits.
var ksmUnitCandidates = []string{"k3s-agent", "k3s"}

// DetectKSMUnit asks the node's systemd which of k3s-agent.service /
// k3s.service is active, so the KSM drop-in, the restart and the published
// ActiveEnterTimestamp all target the unit that really owns containerd.
//
// It asks systemd rather than looking for unit files: on a live k3s server
// the file-based pick chose k3s-agent, which systemd does not run there, and
// so wrote the drop-in to, published, and would have restarted — that is,
// started — the wrong unit.
//
// It never guesses. A failed systemctl call is an error, not "try the next
// one", and a node where neither unit is active (one that is not k3s, or
// whose k3s is mid-restart) is an error too, so the caller can retry later.
func DetectKSMUnit(run CommandRunner) (string, error) {
	for _, name := range ksmUnitCandidates {
		out, err := run.Run("systemctl", "show", name+".service", "-p", "ActiveState", "--value")
		if err != nil {
			return "", fmt.Errorf("systemctl show %s.service -p ActiveState: %w: %s", name, err, strings.TrimSpace(out))
		}
		if strings.TrimSpace(out) == "active" {
			return name, nil
		}
	}
	return "", fmt.Errorf("neither of %v is active on this node", ksmUnitCandidates)
}

// boolKnob renders a bool as the "1"/"0" vocabulary sysfs knobs expect,
// which is not the "yes"/"no" vocabulary systemd properties use (see
// readBool in observe.go for that one).
func boolKnob(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// applyTunedProfile runs `tuned-adm profile <profile>` when the node's
// currently active profile disagrees with spec. Unlike the KSM drop-in and
// the CPU manager policy, this does not gate needsRestart: tuned profiles
// own sysctls, governor and scheduler, all of which apply live, and the
// design doc's own proof-of-effect for this setting is `tuned-adm active`
// agreeing, not a restart.
//
// It runs through the injected CommandRunner, which in production enters PID
// 1's namespaces (HostCommandRunner). Running it plainly inside the container
// is not a smaller version of the same thing — it is a different machine: the
// profile would be applied to the container, which owns none of the sysctls,
// governor or scheduler the profile exists to set, and it would write the
// container's /etc/tuned/active_profile while Observe reads the node's. Spec
// and observed would then disagree forever, and the node would sit in Drifted
// with a `tuned-adm` that reported success every time.
//
// Note that both halves of the comparison have to be about the same machine:
// the current profile is read from the node's filesystem under root, so the
// command that changes it has to run on the node too.
func applyTunedProfile(root, profile string, run CommandRunner) error {
	current, err := readString(filepath.Join(root, tunedActiveProfilePath))
	if err != nil {
		return fmt.Errorf("reading current tuned profile: %w", err)
	}
	if current == profile {
		return nil
	}
	if run == nil {
		// Fails loudly rather than falling back to exec'ing in the container:
		// the fallback is precisely the bug this signature exists to prevent,
		// and a silent wrong-machine apply is worse than a refusal.
		return fmt.Errorf("applying tuned profile %s: no command runner", profile)
	}

	if out, err := run.Run("tuned-adm", "profile", profile); err != nil {
		return fmt.Errorf("tuned-adm profile %s: %w: %s", profile, err, strings.TrimSpace(out))
	}
	return nil
}

// RecordedMIGProfile returns the MIG profile the last Apply recorded under
// root, or "" when none was ever recorded. It is the read half of
// migProfileCachePath: the agent's Kubernetes-facing loop turns this into the
// node label the NVIDIA GPU operator watches (see cmd/agent/main.go), which
// is the step Apply deliberately cannot take.
//
// A missing file is "" and no error — a node no NodeTuning has ever asked for
// a MIG profile on is not a broken node.
func RecordedMIGProfile(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, migProfileCachePath))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("reading recorded MIG profile: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// recordMIGProfile persists the desired MIG profile under root. See
// migProfileCachePath's doc for why this does not itself reach the
// Kubernetes API.
func recordMIGProfile(root, profile string) error {
	path := filepath.Join(root, migProfileCachePath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(profile), 0o644); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeFileIfChanged writes content to path only if the file does not
// already hold it byte-for-byte, and reports whether it wrote. A missing
// file counts as different from any non-empty content, so the first Apply
// on a fresh node always reports changed.
func writeFileIfChanged(path, content string) (changed bool, err error) {
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if err == nil && string(existing) == content {
		return false, nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}

// writeSysfsKnobTolerant writes value to a sysfs knob under root and
// swallows any error. The kernel refuses some KSM knobs outright once the
// setting they configure has already taken effect (merge_across_nodes
// returns EBUSY once any page is merged), so a writer that treated every
// refusal as fatal would fail on every apply cycle after the first, forever,
// on a real cluster — this was observed for real and is why every scanner
// knob is written individually rather than as a batch that aborts on the
// first error. It still creates the parent directory so tests that run
// without a real /sys tree behave the same as a live node, where the
// directory already exists and MkdirAll on an existing directory is a no-op.
func writeSysfsKnobTolerant(path, value string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(path, []byte(value), 0o644)
}

// restartableUnits is the compile-time allowlist of systemd units the agent
// may ever be told to restart. This, with smart.go, is the agent's security boundary
// (see the package doc and the design doc's Security section): the agent
// runs privileged with hostPID, which is host-root-equivalent, so once a
// restart target is reachable from the CRD or from any argument a spec could
// influence, "restart a unit" is arbitrary root on every node. It is
// therefore a fixed map literal with no path from NodeTuningSpec, or from
// anything else in this package, to its contents.
var restartableUnits = map[string]bool{
	"k3s":        true,
	"k3s-agent":  true,
	"kubelet":    true,
	"containerd": true,
}

// IsRestartable reports whether unit is on the compile-time allowlist Task 6
// checks before scheduling any restart. It is a plain map lookup rather than
// a prefix/pattern match on purpose: "../k3s" or any other unit that merely
// contains an allowlisted name must not pass.
func IsRestartable(unit string) bool {
	return restartableUnits[unit]
}
