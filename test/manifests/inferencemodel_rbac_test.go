package manifests

import "testing"

// A model names an image and arguments the manager runs: only administrators write one.
// The HearthService webhook reads the same right, so this guards both.
func TestOnlyAdministratorsWriteInferenceModels(t *testing.T) {
	roles := ClusterRoles(t, tierRoleFiles(t)...)
	viewer, editor := AggregatedRules(roles, "viewer"), AggregatedRules(roles, "editor")
	admin := AggregatedRules(roles, "admin")
	for _, verb := range []string{"create", "update", "patch", "delete"} {
		a := Access{Group: "services.hearthrack.com", Resource: "inferencemodels", Verb: verb}
		if Grants(editor, a) || Grants(viewer, a) {
			t.Errorf("operators or viewers may %s inferencemodels", verb)
		}
		if !Grants(admin, a) {
			t.Errorf("administrators may not %s inferencemodels", verb)
		}
	}
	if !Grants(viewer, Access{Group: "services.hearthrack.com", Resource: "inferencemodels", Verb: "list"}) {
		t.Error("viewers may not list inferencemodels")
	}
}
