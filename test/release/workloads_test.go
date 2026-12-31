package release

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/hearthrack/hearthrack/internal/updater"
	"github.com/hearthrack/hearthrack/test/manifests"
)

// Every component a release may name has a workload the updater can patch, and
// the updater's RBAC grants get+patch on exactly those workloads: a component
// with no grant fails mid-update, a grant with no component is write access
// nobody needs.
func TestUpdaterRBACIsExactlyItsWorkloads(t *testing.T) {
	w := updater.DefaultWorkloads()
	keys := make([]string, 0, len(w))
	for k := range w {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	comps := slices.Sorted(slices.Values(updater.Components))
	if !slices.Equal(keys, comps) {
		t.Fatalf("workloads %v, components %v", keys, comps)
	}

	want := map[string]bool{} // "namespace/resource/name"
	for _, wl := range w {
		want[wl.Namespace+"/"+strings.ToLower(wl.Kind)+"s/"+wl.Name] = true
		if also := wl.Also; also != nil {
			want[also.Namespace+"/"+strings.ToLower(also.Kind)+"s/"+also.Name] = true
		}
	}
	got := map[string]bool{}
	roles := manifests.Roles(t, filepath.Join(manifests.Root(t), "deploy", "kubernetes", "updater", "rbac.yaml"))
	for _, role := range roles {
		for _, rule := range role.Rules {
			if !slices.Contains(rule.APIGroups, "apps") {
				continue
			}
			if len(rule.ResourceNames) == 0 {
				t.Errorf("Role %s/%s grants apps %v on every object", role.Namespace, role.Name, rule.Resources)
			}
			if !slices.Contains(rule.Verbs, "get") || !slices.Contains(rule.Verbs, "patch") {
				t.Errorf("Role %s/%s: verbs %v, want get and patch", role.Namespace, role.Name, rule.Verbs)
			}
			for _, res := range rule.Resources {
				for _, n := range rule.ResourceNames {
					got[role.Namespace+"/"+res+"/"+n] = true
				}
			}
		}
	}
	for k := range want {
		if !got[k] {
			t.Errorf("no grant for workload %s", k)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("grant %s is not a workload the updater patches", k)
		}
	}
}
