package manifests

import (
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

// TestOperatorsCannotLabelNamespaces holds the premise of the FrameJob volume
// and Secret opt-ins: a namespace label (frame.plume-labs.io/job-volumes or
// job-secrets=allowed) decides whether a FrameJob may mount a PVC or read a
// Secret there, so the people who create
// FrameJobs must not be able to set it. frame:operators reaches every
// namespace through FrameJob creation; if it could also update or patch a
// namespace, the opt-in would be a formality.
func TestOperatorsCannotLabelNamespaces(t *testing.T) {
	root := Root(t)
	files := AllYAMLFiles(t, root+"/deploy")
	files = append(files, AllYAMLFiles(t, root+"/config/rbac")...)

	clusterRoles := ClusterRoles(t, files...)
	roles := Roles(t, files...)

	rulesOf := func(ref rbacv1.RoleRef, ns string) []rbacv1.PolicyRule {
		if ref.Kind == "Role" {
			return roles[ns+"/"+ref.Name].Rules
		}
		cr, ok := clusterRoles[ref.Name]
		if !ok {
			t.Errorf("binding refers to ClusterRole %q, which no shipped manifest defines: "+
				"cannot prove what it grants", ref.Name)
			return nil
		}
		if cr.AggregationRule != nil && strings.HasPrefix(ref.Name, "frame-") {
			return AggregatedRules(clusterRoles, strings.TrimPrefix(ref.Name, "frame-"))
		}
		return cr.Rules
	}

	type binding struct {
		where string
		ref   rbacv1.RoleRef
		ns    string
	}
	var bound []binding
	for _, path := range files {
		for name, crb := range ClusterRoleBindings(t, path) {
			if Has(SubjectNames(crb.Subjects), "Group:frame:operators") {
				bound = append(bound, binding{path + " " + name, crb.RoleRef, ""})
			}
		}
		for name, rb := range RoleBindings(t, path) {
			if Has(SubjectNames(rb.Subjects), "Group:frame:operators") {
				bound = append(bound, binding{path + " " + name, rb.RoleRef, rb.Namespace})
			}
		}
	}
	if len(bound) == 0 {
		t.Fatal("found no binding for frame:operators: the scan is not reading what it claims")
	}
	for _, b := range bound {
		rules := rulesOf(b.ref, b.ns)
		for _, verb := range []string{"create", "update", "patch"} {
			a := Access{Group: "", Resource: "namespaces", Verb: verb}
			if Grants(rules, a) {
				t.Errorf("%s grants frame:operators %s: they could opt their own namespace "+
					"into FrameJob PVC volumes", b.where, a)
			}
		}
	}
}
