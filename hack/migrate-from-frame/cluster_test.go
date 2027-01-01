package main

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	fakedisco "k8s.io/client-go/discovery/fake"
	dynfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

var oldU = schema.GroupVersionResource{Group: "frame.plume-labs.io", Version: "v1beta1", Resource: "frameusers"}
var newU = schema.GroupVersionResource{Group: "hearthrack.com", Version: "v1beta1", Resource: "hearthusers"}

func mk(api, kind, ns, name, uid string, extra map[string]any) *unstructured.Unstructured {
	o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": api, "kind": kind}}
	maps.Copy(o.Object, extra)
	o.SetName(name)
	o.SetNamespace(ns)
	o.SetUID(types.UID(uid))
	return o
}

func rig(t *testing.T, objs ...runtime.Object) *tool {
	kinds := map[schema.GroupVersionResource]string{oldU: "FrameUserList", newU: "HearthUserList", secrets: "SecretList", nodes: "NodeList",
		pods: "PodList", quotas: "ResourceQuotaList", namespaces: "NamespaceList", deployments: "DeploymentList", daemonsets: "DaemonSetList",
		priorityClasses: "PriorityClassList", crds: "CustomResourceDefinitionList", clusterBindings: "ClusterRoleBindingList", roles: "RoleList",
		roleBindings: "RoleBindingList", mutating: "MutatingWebhookConfigurationList", validating: "ValidatingWebhookConfigurationList",
		jobs: "JobList", clusterRoles: "ClusterRoleList"}
	d := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, objs...)
	disco := &fakedisco.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{
		{GroupVersion: "frame.plume-labs.io/v1beta1", APIResources: []metav1.APIResource{{Name: "frameusers", Kind: "FrameUser", Namespaced: true, Verbs: []string{"list", "patch"}}}},
		{GroupVersion: "services.plume-labs.io/v1beta1"},
	}}}
	tl := &tool{dyn: d, disco: disco, apply: true, backup: t.TempDir() + "/b"}
	if err := tl.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return tl
}

func manager() *unstructured.Unstructured {
	return mk("apps/v1", "Deployment", newNS, "hearthrack-controller-manager", "m", map[string]any{"status": map[string]any{"availableReplicas": int64(1)}})
}

// A cleanup cut half way deleted the old user; a panicked rollback must not delete the only one left.
func TestRollbackKeepsACopyWhoseOriginalIsGone(t *testing.T) {
	c := mk("hearthrack.com/v1beta1", "HearthUser", "cluster-control", "ada", "new", map[string]any{"status": map[string]any{"passwordHash": "KEEP"}})
	c.SetAnnotations(map[string]string{markAnnotation: "old"})
	tl := rig(t, c)
	err := tl.rollback(context.Background())
	got, _ := tl.get(context.Background(), newU, "cluster-control", "ada")
	if got == nil {
		t.Fatalf("the only account left was deleted (rollback err: %v)", err)
	}
}

// One never copied is not one deleted since.
func TestCleanupRefusesAnObjectNeverCopied(t *testing.T) {
	tl := rig(t, manager(), mk("frame.plume-labs.io/v1beta1", "FrameUser", "cluster-control", "ada", "old", map[string]any{"status": map[string]any{"passwordHash": "KEEP"}}))
	err := tl.cleanup(context.Background())
	got, _ := tl.get(context.Background(), oldU, "cluster-control", "ada")
	if got == nil {
		t.Fatalf("an account never copied was deleted, no backup either (cleanup err: %v)", err)
	}
}

// A Secret of the new name that differs must be said, not skipped.
func TestCopySecretsReportsADifferentTarget(t *testing.T) {
	tl := rig(t,
		mk("v1", "Secret", oldNS, "bmc-a", "s1", map[string]any{"type": "Opaque", "data": map[string]any{"password": "bmV3"}}),
		mk("v1", "Secret", newNS, "bmc-a", "s2", map[string]any{"type": "Opaque", "data": map[string]any{"password": "b2xk"}}))
	if err := tl.copySecrets(context.Background()); err == nil {
		t.Fatal("a stale target Secret was accepted silently")
	}
}

// A second move after a rollback carries what changed in between.
func TestTwinFollowsAChangedValue(t *testing.T) {
	got := converter{}.twins(map[string]string{"frame.plume-labs.io/service-class": "LOW", "hearthrack.com/service-class": "HIGH"})
	if got["hearthrack.com/service-class"] != "LOW" {
		t.Fatalf("stale twin kept silently: %v", got)
	}
}

// A site binding to an old group is carried or reported.
func TestBindingToAnOldGroup(t *testing.T) {
	tl := rig(t, mk("rbac.authorization.k8s.io/v1", "RoleBinding", "apps", "site", "rb", map[string]any{
		"subjects": []any{map[string]any{"kind": "Group", "name": "frame:operators", "apiGroup": "rbac.authorization.k8s.io"}},
		"roleRef":  map[string]any{"kind": "Role", "name": "x"}}))
	if err := tl.copyBindings(context.Background()); err != nil {
		t.Skip("reported")
	}
	o, _ := tl.get(context.Background(), roleBindings, "apps", "site")
	s, _, _ := unstructured.NestedSlice(o.Object, "subjects")
	if len(s) != 2 {
		t.Fatalf("group binding silently left on the old group: %v", s)
	}
}

func TestStaleBackupIsRefused(t *testing.T) {
	u := mk("frame.plume-labs.io/v1beta1", "FrameUser", "cluster-control", "ada", "old", map[string]any{"status": map[string]any{"passwordHash": "KEEP"}})
	tl := rig(t, u)
	other := mk("frame.plume-labs.io/v1beta1", "FrameUser", "cluster-control", "someone-else", "zz", nil)
	if err := tl.save("frameusers.frame.plume-labs.io", []unstructured.Unstructured{*other}); err != nil {
		t.Fatal(err)
	}
	if err := tl.save("frameusers.frame.plume-labs.io", tl.old["FrameUser"]); err == nil {
		b, _ := os.ReadFile(tl.backup + "/frameusers.frame.plume-labs.io.json")
		if !strings.Contains(string(b), `"name": "ada"`) {
			t.Fatal("a backup without the account to migrate was accepted as its backup")
		}
	}
}

func TestPendingCopyGetsItsStatus(t *testing.T) {
	ctx := context.Background()
	u := mk("frame.plume-labs.io/v1beta1", "FrameUser", "cluster-control", "ada", "old", map[string]any{"status": map[string]any{"passwordHash": "KEEP"}})
	c := mk("hearthrack.com/v1beta1", "HearthUser", "cluster-control", "ada", "new", nil)
	c.SetAnnotations(map[string]string{markAnnotation: markPending})
	tl := rig(t, u, c)
	if err := tl.copyCR(ctx, tl.kinds[0], u); err != nil {
		t.Fatal(err)
	}
	got, _ := tl.get(ctx, newU, "cluster-control", "ada")
	h, _, _ := unstructured.NestedString(got.Object, "status", "passwordHash")
	if h != "KEEP" || got.GetAnnotations()[markAnnotation] != "old" {
		t.Fatalf("not resumed: %v", got.Object)
	}
}

// ready is a cluster whose backup is made, as move leaves it.
func ready(t *testing.T, objs ...runtime.Object) *tool {
	t.Helper()
	tl := rig(t, append(objs, mk("v1", "Namespace", "", "kube-system", "this-cluster", nil))...)
	if err := tl.ownBackup(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	for _, k := range tl.kinds {
		if err := tl.save(backupName(k), tl.old[k.name]); err != nil {
			t.Fatal(err)
		}
	}
	return tl
}

func oldUser(annotations map[string]string) *unstructured.Unstructured {
	u := mk("frame.plume-labs.io/v1beta1", "FrameUser", "cluster-control", "ada", "old",
		map[string]any{"status": map[string]any{"passwordHash": "KEEP"}})
	u.SetAnnotations(annotations)
	return u
}

func copyOfUser() *unstructured.Unstructured {
	c := mk("hearthrack.com/v1beta1", "HearthUser", "cluster-control", "ada", "new", nil)
	c.SetAnnotations(map[string]string{markAnnotation: "old"})
	return c
}

func (t *tool) has(gvr schema.GroupVersionResource) bool {
	o, _ := t.get(context.Background(), gvr, "cluster-control", "ada")
	return o != nil
}

func TestCleanup(t *testing.T) {
	moved := map[string]string{movedAnnotation: "new"}
	for name, tc := range map[string]struct {
		objs    []runtime.Object
		spoil   func(*tool)
		deletes bool
	}{
		"copied":                       {objs: []runtime.Object{oldUser(moved), copyOfUser()}, deletes: true},
		"copy deleted since":           {objs: []runtime.Object{oldUser(moved)}, deletes: true},
		"never copied, but backed up":  {objs: []runtime.Object{oldUser(nil)}},
		"copied, missing from backup":  {objs: []runtime.Object{oldUser(moved), copyOfUser()}, spoil: func(tl *tool) { _ = os.Remove(tl.backup + "/frameusers.frame.plume-labs.io.json") }},
		"copied, another cluster's":    {objs: []runtime.Object{oldUser(moved), copyOfUser()}, spoil: func(tl *tool) { _ = os.WriteFile(tl.backup+"/"+clusterFile, []byte("other"), 0o600) }},
		"copied, then the old changed": {objs: []runtime.Object{oldUser(moved), copyOfUser()}, spoil: func(tl *tool) { tl.old["FrameUser"][0].Object["status"] = map[string]any{"passwordHash": "LATER"} }},
	} {
		t.Run(name, func(t *testing.T) {
			tl := ready(t, append(tc.objs, manager())...)
			if tc.spoil != nil {
				tc.spoil(tl)
			}
			err := tl.cleanup(context.Background())
			// The fake cluster has no CRD to delete, so even a good cleanup ends on an error.
			if tl.has(oldU) == tc.deletes || (!tc.deletes && err == nil) {
				t.Errorf("old object there: %v, err: %v", tl.has(oldU), err)
			}
		})
	}
}

func TestRollback(t *testing.T) {
	// Even with a good backup, a copy that is all that is left stops everything.
	tl := ready(t, copyOfUser())
	if err := tl.rollback(context.Background()); err == nil || !tl.has(newU) {
		t.Errorf("err = %v, copy there: %v", err, tl.has(newU))
	}
	// With its original there, the copy goes and the original forgets it moved.
	tl = ready(t, oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser())
	if err := tl.rollback(context.Background()); err != nil || tl.has(newU) {
		t.Fatalf("err = %v, copy there: %v", err, tl.has(newU))
	}
	o, _ := tl.get(context.Background(), oldU, "cluster-control", "ada")
	if o == nil || o.GetAnnotations()[movedAnnotation] != "" {
		t.Errorf("old object = %v", o)
	}
}

func TestMoveRefusesAChangedOriginal(t *testing.T) {
	c := copyOfUser()
	c.SetAnnotations(map[string]string{markAnnotation: "old", contentAnnotation: "of something else"})
	tl := rig(t, oldUser(nil), c)
	if err := tl.copyCR(context.Background(), tl.kinds[0], &tl.old["FrameUser"][0]); err == nil {
		t.Error("a copy older than its original was taken for done")
	}
}

func TestADownloadIsRefused(t *testing.T) {
	job := mk("batch/v1", "Job", "apps", "fetch", "j", nil)
	job.SetLabels(map[string]string{"services.plume-labs.io/model-files": "x"})
	for want, status := range map[bool]map[string]any{true: {}, false: {"conditions": []any{map[string]any{"type": "Complete", "status": "True"}}}} {
		job.Object["status"] = status
		why, err := rig(t, job).refusals(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(why, " "), "downloading"); got != want {
			t.Errorf("status %v: refused %v", status, got)
		}
	}
}

// Its role cannot change, and the old one knows nothing of the new kinds.
func TestABindingToAnOldRoleGetsATwin(t *testing.T) {
	tl := rig(t, mk("rbac.authorization.k8s.io/v1", "RoleBinding", "apps", "team", "rb", map[string]any{
		"subjects": []any{map[string]any{"kind": "Group", "name": "frame:viewers"}, map[string]any{"kind": "User", "name": "ada"}},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "frame-framejob-viewer-role"}}))
	if err := tl.copyBindings(context.Background()); err != nil {
		t.Fatal(err)
	}
	o, _ := tl.get(context.Background(), roleBindings, "apps", "team-hearthrack")
	if o == nil {
		t.Fatal("no twin")
	}
	want := `[{"kind":"Group","name":"hearthrack:viewers"},{"kind":"User","name":"ada"}]`
	if role, _, _ := unstructured.NestedString(o.Object, "roleRef", "name"); role != "hearthrack-hearthjob-viewer-role" || asJSON(o.Object["subjects"]) != want {
		t.Errorf("twin = %v", o.Object)
	}
}

// What began while the writers were stopping is seen, and the old version comes back.
func TestMoveLooksAgainOnceTheWritersAreStopped(t *testing.T) {
	ctx := context.Background()
	old := mk("apps/v1", "Deployment", oldNS, "frame-controller-manager", "d", map[string]any{"spec": map[string]any{
		"replicas": int64(1), "selector": map[string]any{"matchLabels": map[string]any{"app": "m"}}}})
	tl := rig(t, oldUser(nil), old, mk("v1", "Namespace", "", "kube-system", "this-cluster", nil))
	late := mk("batch/v1", "Job", "apps", "fetch", "j", nil)
	late.SetLabels(map[string]string{"services.plume-labs.io/model-files": "x"})
	fake := tl.dyn.(*dynfake.FakeDynamicClient)
	begun := false
	fake.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		if !begun {
			begun = true
			return false, nil, fake.Tracker().Create(jobs, late, "apps")
		}
		return false, nil, nil
	})
	err := tl.move(ctx)
	o, _ := tl.get(ctx, deployments, oldNS, "frame-controller-manager")
	n, _, _ := unstructured.NestedInt64(o.Object, "spec", "replicas")
	if err == nil || !begun || n != 1 || tl.has(newU) {
		t.Errorf("err = %v, looked at after the stop: %v, replicas = %d, copied: %v", err, begun, n, tl.has(newU))
	}
}

// Marking an object as moved is not changing it, or no move could be taken up again.
func TestTheMarkIsNotAChange(t *testing.T) {
	if content(oldUser(nil)) != content(oldUser(map[string]string{movedAnnotation: "new"})) {
		t.Error("the mark changes the content")
	}
	if content(oldUser(nil)) == content(oldUser(map[string]string{"frame.plume-labs.io/note": "x"})) {
		t.Error("a real change is not seen")
	}
}

type realDisco struct {
	*fakedisco.FakeDiscovery
	pref []*metav1.APIResourceList
}

func (r *realDisco) ServerPreferredResources() ([]*metav1.APIResourceList, error) { return r.pref, nil }

func serve(tl *tool, gv string, rs ...metav1.APIResource) {
	tl.disco = &realDisco{tl.disco.(*fakedisco.FakeDiscovery), []*metav1.APIResourceList{{GroupVersion: gv, APIResources: rs}}}
}

func out(f func()) string {
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	f()
	_ = w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	return string(b)
}

// Cleanup fails on its first deletion, after stripping the old keys.
func TestNoRollbackOnceKeysAreStripped(t *testing.T) {
	ctx := context.Background()
	ns := mk("v1", "Namespace", "", "apps", "n", nil)
	ns.SetLabels(map[string]string{"frame.plume-labs.io/job-secrets": "allowed", "hearthrack.com/job-secrets": "allowed"})
	tl := ready(t, oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser(), mgr(), ns)
	serve(tl, "v1", metav1.APIResource{Name: "namespaces", Kind: "Namespace", Verbs: []string{"list", "patch"}})
	fake := tl.dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("delete", "frameusers", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("api blip") })
	cerr := tl.cleanup(ctx)
	rerr := tl.rollback(ctx)
	got, _ := tl.get(ctx, namespaces, "", "apps")
	t.Logf("cleanup err=%v rollback err=%v labels=%v", cerr, rerr, got.GetLabels())
	if rerr == nil {
		t.Error("rollback accepted once a cleanup has begun")
	}
	if rerr == nil && got.GetLabels()["frame.plume-labs.io/job-secrets"] == "" {
		t.Error("rollback accepted, old keys gone")
	}
}

func TestASecondMoveFreesTheNewAgents(t *testing.T) {
	ctx := context.Background()
	ds := mk("apps/v1", "DaemonSet", "kube-system", "hearthrack-node-tuning-agent", "d", map[string]any{"spec": map[string]any{
		"selector": map[string]any{"matchLabels": map[string]any{"app": "a"}}, "template": map[string]any{"spec": map[string]any{}}}})
	tl := ready(t, oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser(), ds)
	if err := tl.rollback(ctx); err != nil {
		t.Fatal(err)
	}
	tl.backup = t.TempDir() + "/fresh"
	err := tl.move(ctx)
	got, _ := tl.get(ctx, daemonsets, "kube-system", "hearthrack-node-tuning-agent")
	v, _, _ := unstructured.NestedString(got.Object, "spec", "template", "spec", "nodeSelector", stoppedKey)
	t.Logf("second move err=%v selector=%q", err, v)
	if v != "" {
		t.Error("new DaemonSet still pinned to no node after rollback and second move")
	}
}

func TestCleanupRefusesASecretWithoutCopy(t *testing.T) {
	tl := ready(t, oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser(), mgr(),
		mk("v1", "Secret", oldNS, "bmc-late", "s", map[string]any{"type": "Opaque", "data": map[string]any{"password": "eA=="}}),
		mk("v1", "Secret", oldNS, "control-sa-token", "c", map[string]any{"type": "kubernetes.io/service-account-token"}))
	serve(tl, "v1", metav1.APIResource{Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: []string{"list", "patch"}})
	var err error
	o := out(func() { err = tl.cleanup(context.Background()); _ = tl.leftovers(context.Background()) })
	t.Logf("cleanup err=%v out=%s", err, o)
	if !tl.has(oldU) {
		t.Error("the cleanup went on")
	}
	if !strings.Contains(o, "bmc-late") {
		t.Error("Secret with no copy neither refused nor listed")
	}
}

func mgr() *unstructured.Unstructured {
	m := manager()
	m.Object["spec"] = map[string]any{"replicas": int64(1), "selector": map[string]any{"matchLabels": map[string]any{"app": "m"}}}
	return m
}

// A lost backup directory, every original still in the cluster.
func TestRollbackWithoutBackupDir(t *testing.T) {
	tl := ready(t, oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser())
	tl.backup = t.TempDir() + "/lost"
	if err := tl.rollback(context.Background()); err != nil || tl.has(newU) || !tl.has(oldU) {
		t.Errorf("err = %v, copy there: %v, original there: %v", err, tl.has(newU), tl.has(oldU))
	}
}

// A node that is down never confirms its pod is gone; one that is up does.
func TestAnAgentStuckOnADeadNodeIsNotWaitedFor(t *testing.T) {
	ds := mk("apps/v1", "DaemonSet", kubeSystem, "frame-node-tuning-agent", "d", map[string]any{"spec": map[string]any{
		"selector": map[string]any{"matchLabels": map[string]any{"app": "a"}}}})
	for name, tc := range map[string]struct {
		ready    string
		deleting bool
		wait     bool
	}{
		"silent node": {"Unknown", true, false}, "node up": {"True", true, true}, "node not ready": {"False", true, true},
		"no such node": {"", true, false}, "not being deleted": {"Unknown", false, true},
	} {
		pod := mk("v1", "Pod", kubeSystem, "agent-x", "p", map[string]any{"spec": map[string]any{"nodeName": "n1"}})
		pod.SetLabels(map[string]string{"app": "a"})
		if tc.deleting {
			now := metav1.Now()
			pod.SetDeletionTimestamp(&now)
		}
		node := mk("v1", "Node", "", "n1", "n", map[string]any{"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": tc.ready}}}})
		objs := []runtime.Object{ds.DeepCopy(), pod}
		if tc.ready != "" {
			objs = append(objs, node)
		}
		left, err := rig(t, objs...).running(context.Background(), oldWriters)
		if err != nil || (left != nil) != tc.wait {
			t.Errorf("%s: waits for %v, err %v", name, left, err)
		}
	}
}

// A cleanup cut short, then its backup lost: what is left is saved again and goes.
func TestACleanupEndsWithoutItsBackup(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		begun   bool
		objs    []runtime.Object
		deletes bool
	}{
		"begun":                  {true, []runtime.Object{oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser()}, true},
		"begun, one never moved": {true, []runtime.Object{oldUser(nil)}, false},
		"not begun":              {false, []runtime.Object{oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser()}, false},
	} {
		tl := ready(t, append(tc.objs, manager())...)
		if tc.begun {
			if err := tl.markCleaning(ctx, "true"); err != nil {
				t.Fatal(err)
			}
		}
		tl.backup = t.TempDir() + "/lost"
		err := tl.cleanup(ctx)
		if tl.has(oldU) == tc.deletes || (!tc.deletes && err == nil) {
			t.Errorf("%s: old object there: %v, err: %v", name, tl.has(oldU), err)
		}
		if saved, _ := tl.saved("frameusers.frame.plume-labs.io"); tc.deletes && len(saved) != 1 {
			t.Errorf("%s: deleted without being saved again", name)
		}
	}
}

// On a cluster that never moved, a rollback would only stop the console.
func TestRollbackNeedsSomethingToRollBack(t *testing.T) {
	ctx := context.Background()
	console := func() *unstructured.Unstructured {
		return mk("apps/v1", "Deployment", "cluster-control", "cluster-control-ui", "ui", map[string]any{"spec": map[string]any{
			"replicas": int64(3), "selector": map[string]any{"matchLabels": map[string]any{"app": "ui"}}}})
	}
	halted := mk("apps/v1", "Deployment", oldNS, "frame-controller-manager", "d", map[string]any{"spec": map[string]any{"replicas": int64(0)}})
	halted.SetAnnotations(map[string]string{stoppedKey: "1"})
	for name, tc := range map[string]struct {
		objs []runtime.Object
		goes bool
	}{
		"never moved":                 {[]runtime.Object{oldUser(nil), console()}, false},
		"a rollback cut after copies": {[]runtime.Object{oldUser(nil), console(), halted}, true},
		"moved":                       {[]runtime.Object{oldUser(map[string]string{movedAnnotation: "new"}), copyOfUser(), console()}, true},
	} {
		tl := ready(t, tc.objs...)
		tl.backup = t.TempDir() + "/lost"
		err := tl.rollback(ctx)
		o, _ := tl.get(ctx, deployments, "cluster-control", "cluster-control-ui")
		n, _, _ := unstructured.NestedInt64(o.Object, "spec", "replicas")
		if (err == nil) != tc.goes || (n == 0) != tc.goes {
			t.Errorf("%s: err %v, console at %d", name, err, n)
		}
	}
}
