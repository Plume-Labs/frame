package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	oldNS = "frame-system"
	newNS = "hearthrack-system"

	// markAnnotation, on a copied object, is the UID it was copied from, or
	// markPending until its status is written too.
	markAnnotation = "hearthrack.com/migrated-from"
	markPending    = "pending"
	// contentAnnotation, on the copy, is a hash of what was copied.
	contentAnnotation = "hearthrack.com/migrated-content"
	// movedAnnotation, on the old object, is its finished copy's UID. It is what
	// tells a copy somebody deleted since from one never made.
	movedAnnotation = "hearthrack.com/migrated-to"
)

var groups = map[string]string{
	"frame.plume-labs.io":    "hearthrack.com",
	"services.plume-labs.io": "services.hearthrack.com",
}

// domains turns every API group, label and annotation prefix of the old name.
var domains = strings.NewReplacer(
	"services.plume-labs.io/frameservice", "services.hearthrack.com/hearthservice", // the label names the kind
	"rbac.frame.plume-labs.io", "rbac.hearthrack.com",
	"services.plume-labs.io", "services.hearthrack.com",
	"frame.plume-labs.io", "hearthrack.com",
)

func isOld(s string) bool { return domains.Replace(s) != s }

// isNewKey says whether a label or annotation key is under the new name.
func isNewKey(key string) bool {
	domain, _, _ := strings.Cut(key, "/")
	return slices.Contains([]string{"hearthrack.com", "services.hearthrack.com", "rbac.hearthrack.com"}, domain)
}

func newKind(kind string) string {
	if rest, ok := strings.CutPrefix(kind, "Frame"); ok {
		return "Hearth" + rest
	}
	return kind
}

func newResource(plural string) string {
	if rest, ok := strings.CutPrefix(plural, "frame"); ok {
		return "hearth" + rest
	}
	return plural
}

func newName(name string) string {
	if rest, ok := strings.CutPrefix(name, "frame-"); ok {
		return "hearthrack-" + rest
	}
	return name
}

// newRole follows the kind in a role's name too: frame-framejob-viewer-role.
func newRole(name string) string {
	if !strings.HasPrefix(name, "frame-") {
		return name
	}
	return strings.ReplaceAll(newName(name), "-frame", "-hearth")
}

// newSubject is who a binding's subject is under the new name, and whether that
// is somebody else: the operator's accounts and the sign-in's groups are.
func newSubject(s map[string]any) (map[string]any, bool) {
	out := maps.Clone(s)
	name, _ := s["name"].(string)
	switch group, isGroup := strings.CutPrefix(name, "frame:"); {
	case s["kind"] == "Group" && isGroup:
		out["name"] = "hearthrack:" + group
	case s["namespace"] == oldNS:
		out["namespace"], out["name"] = newNS, newName(name)
	default:
		return s, false
	}
	return out, true
}

// content is what of an object is worth comparing: not what the apiserver or
// this tool writes on it.
func content(o *unstructured.Unstructured) string {
	c := o.DeepCopy()
	for _, f := range []string{"resourceVersion", "managedFields", "finalizers", "generation", "deletionTimestamp", "deletionGracePeriodSeconds"} {
		unstructured.RemoveNestedField(c.Object, "metadata", f)
	}
	annotations := c.GetAnnotations()
	delete(annotations, movedAnnotation)
	c.SetAnnotations(annotations)
	if len(annotations) == 0 { // as one that never had any
		unstructured.RemoveNestedField(c.Object, "metadata", "annotations")
	}
	b, _ := json.Marshal(c.Object)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func newNamespace(ns string) string {
	if ns == oldNS {
		return newNS
	}
	return ns
}

// converter knows which object names change: Secrets of the operator's
// namespace and PriorityClasses. Any other name starting with "frame-" is
// somebody's own.
type converter struct{ renamed map[string]bool }

func (c converter) str(s string) string {
	switch {
	case s == oldNS:
		return newNS
	case c.renamed[s]:
		return newName(s)
	case isOld(s):
		return domains.Replace(s)
	}
	return s
}

func (c converter) value(v any) any {
	switch v := v.(type) {
	case string:
		return c.str(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = c.value(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[domains.Replace(k)] = c.value(e)
		}
		return out
	}
	return v
}

func (c converter) meta(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if k == "kubectl.kubernetes.io/last-applied-configuration" {
			continue
		}
		if k == "app.kubernetes.io/managed-by" || k == "app.kubernetes.io/part-of" {
			v = newName(v)
		}
		out[domains.Replace(k)] = c.str(v)
	}
	return out
}

// skipped are the kinds not recreated. A finished FrameJob whose workload is
// gone would be submitted again: its controller does not look at the phase
// before it creates.
var skipped = map[string]string{"FrameJob": "archived only: recreating one could run it again"}

// unfinished says why an object stops the migration, "" when it does not.
func unfinished(o *unstructured.Unstructured) string {
	phase, _, _ := unstructured.NestedString(o.Object, "status", "phase")
	terminal := map[string][]string{
		"FrameInstall":        {"Ready", "Failed"},
		"FrameOSDReplacement": {"Succeeded", "Failed", "Cancelled"},
		"FrameCephAction":     {"Done", "Failed", "Refused"},
		"FrameDiskClaim":      {"Ready", "Failed"},
		"FrameUpdate":         {"Succeeded", "RolledBack", "Refused", "Failed"},
	}
	if want, ok := terminal[o.GetKind()]; ok && !slices.Contains(want, phase) {
		return fmt.Sprintf("is not finished (phase %q)", phase)
	}
	if o.GetDeletionTimestamp() != nil {
		return "is being deleted"
	}
	switch o.GetKind() {
	case "FrameJob":
		conditions, _, _ := unstructured.NestedSlice(o.Object, "status", "conditions")
		for _, c := range conditions {
			if m, _ := c.(map[string]any); m["type"] == "Ready" && (m["reason"] == "Completed" || m["reason"] == "Failed") {
				return ""
			}
		}
		return "is not finished"
	case "FrameService":
		rollout, _, _ := unstructured.NestedMap(o.Object, "status", "rollout")
		if rollout["failed"] != nil || (rollout["trying"] != nil && rollout["lastGood"] != nil) {
			// Their record is a hash of the old UID: settings that failed would be tried again.
			return "has settings on trial, or that failed (status.rollout): let the trial end, or put back what works"
		}
		if typ, _, _ := unstructured.NestedString(o.Object, "spec", "type"); typ == "cache" {
			return "is a cache: its StatefulSet selects on an old label, which cannot change; this tool does not move one"
		}
		if o.GetNamespace() == oldNS {
			return "runs its workload in " + oldNS + ", which cannot change namespace"
		}
	}
	return ""
}

// copyOf is the object to create for old, and the status to write on it, nil
// when it has none.
func (c converter) copyOf(old *unstructured.Unstructured) (*unstructured.Unstructured, map[string]any) {
	gv := strings.SplitN(old.GetAPIVersion(), "/", 2)
	out := &unstructured.Unstructured{Object: map[string]any{}}
	out.SetAPIVersion(groups[gv[0]] + "/v1beta1")
	out.SetKind(newKind(old.GetKind()))
	out.SetName(old.GetName())
	out.SetNamespace(newNamespace(old.GetNamespace()))
	out.SetLabels(c.meta(old.GetLabels()))
	annotations := c.meta(old.GetAnnotations())
	delete(annotations, movedAnnotation)
	annotations[markAnnotation], annotations[contentAnnotation] = markPending, content(old)
	out.SetAnnotations(annotations)
	if spec, ok := old.Object["spec"]; ok {
		out.Object["spec"] = c.value(spec)
	}
	status, _ := c.value(old.Object["status"]).(map[string]any)
	switch old.GetKind() {
	case "FrameRelease":
		return out, nil // only the syncer, which checks signatures, writes it
	case "FrameMachine":
		// Requests, acted on once: one the old manager had not reached must not power a machine now.
		unstructured.RemoveNestedField(out.Object, "spec", "powerRequest")
		unstructured.RemoveNestedField(out.Object, "spec", "alertRelease")
	case "FrameService":
		// Both are hashes of the old UID: the next pass gives others.
		unstructured.RemoveNestedField(status, "rollout", "pending")
		unstructured.RemoveNestedField(status, "rollout", "trying")
	}
	renumber(status, old.GetGeneration(), old.GetKind() == "FrameAlert")
	return out, status
}

// renumber moves every *Generation of a status to the copy, whose generation is
// 1: what was current stays current, what was behind stays behind. An alert's
// are its subscriptions', all delivered.
func renumber(v any, current int64, always bool) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			renumber(e, current, always)
		}
	case map[string]any:
		for k, e := range v {
			if n, ok := e.(int64); ok && strings.HasSuffix(strings.ToLower(k), "generation") {
				v[k] = int64(0)
				if n != 0 && (n == current || always) {
					v[k] = int64(1)
				}
				continue
			}
			renumber(e, current, always)
		}
	}
}

// request keys ask a node agent or the controller to act, or approve it to.
// Carried over, one could be acted on twice, and an approval would name
// another generation.
func isRequest(key string) bool {
	_, name, _ := strings.Cut(key, "/")
	return strings.HasPrefix(name, "disk-wipe-") || strings.HasPrefix(name, "tuning-") ||
		slices.Contains([]string{"zfs-scrub-requested", "zfs-scrub-acknowledged", "zfs-scrub-started-at", "zfs-scrub-unsettled"}, name)
}

// busyNode names the request in progress on a Node, "" when there is none.
func busyNode(annotations map[string]string) string {
	for _, k := range slices.Sorted(maps.Keys(annotations)) {
		if _, name, _ := strings.Cut(k, "/"); (isOld(k) || isNewKey(k)) && slices.Contains([]string{
			"tuning-rollout-started", "disk-wipe-request", "zfs-scrub-requested", "zfs-scrub-unsettled"}, name) {
			return k
		}
	}
	return ""
}

// alone are the new keys of in with no old one beside them.
func alone(in map[string]string) []string {
	paired := map[string]bool{stoppedKey: true, movedAnnotation: true, markAnnotation: true, cleanupKey: true}
	for k := range in {
		if isOld(k) {
			paired[domains.Replace(k)] = true
		}
	}
	var out []string
	for k := range in {
		if isNewKey(k) && !paired[k] {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// twins are the new keys to write beside the old ones of in: those missing, those
// that say something else, and, as nil, a request left by a first try. An approval
// names a generation, and every copy starts at 1 again.
func (c converter) twins(in map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		if twin := domains.Replace(k); twin != k && !isRequest(k) {
			if have, there := in[twin]; !there || have != c.str(v) {
				out[twin] = c.str(v)
			}
		}
		if isNewKey(k) && isRequest(k) {
			out[k] = nil
		}
	}
	return out
}
