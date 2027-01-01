// migrate-from-frame moves a cluster installed under the project's former name
// to the hearthrack.com API groups, without deleting a workload or a volume.
//
//	go run ./hack/migrate-from-frame -backup DIR move             # says what it would do
//	go run ./hack/migrate-from-frame -backup DIR -context NAME -apply move      # copies, adds keys, moves owners
//	... install the new version, check it ...
//	go run ./hack/migrate-from-frame -backup DIR -context NAME -apply rollback  # back to the old version
//	go run ./hack/migrate-from-frame -backup DIR -context NAME -apply cleanup   # deletes the old objects: no way back
//
// docs/upgrading.md, "Coming from Frame", is the procedure. Every step can be
// run again: it reads the cluster and skips what is done.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
)

var (
	secrets         = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	nodes           = schema.GroupVersionResource{Version: "v1", Resource: "nodes"}
	jobs            = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
	pods            = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	namespaces      = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	quotas          = schema.GroupVersionResource{Version: "v1", Resource: "resourcequotas"}
	deployments     = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	daemonsets      = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}
	priorityClasses = schema.GroupVersionResource{Group: "scheduling.k8s.io", Version: "v1", Resource: "priorityclasses"}
	crds            = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	clusterBindings = schema.GroupVersionResource{Group: rbacGroup, Version: "v1", Resource: "clusterrolebindings"}
	clusterRoles    = schema.GroupVersionResource{Group: rbacGroup, Version: "v1", Resource: "clusterroles"}
	roles           = schema.GroupVersionResource{Group: rbacGroup, Version: "v1", Resource: "roles"}
	roleBindings    = schema.GroupVersionResource{Group: rbacGroup, Version: "v1", Resource: "rolebindings"}
	mutating        = schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "mutatingwebhookconfigurations"}
	validating      = schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations"}
)

const (
	rbacGroup  = "rbac.authorization.k8s.io"
	kubeSystem = "kube-system"
)

// stoppedKey records, on a Deployment this tool stopped, how many replicas it
// had. On a DaemonSet it is the node label no node has.
const stoppedKey = "hearthrack.com/stopped-by-migration"

// oldQuotas are what the quota controller made in each namespace it covers.
var oldQuotas = []string{"frame-high", "frame-medium", "frame-low"}

type workload struct {
	gvr      schema.GroupVersionResource
	ns, name string
}

var (
	oldWriters = []workload{
		{deployments, oldNS, "frame-controller-manager"}, {deployments, oldNS, "frame-provisiond"},
		{deployments, oldNS, "frame-updater"}, {deployments, oldNS, "frame-release-sync"},
		{daemonsets, kubeSystem, "frame-node-tuning-agent"}, {daemonsets, kubeSystem, "frame-node-updates"},
		consoleAuth, consoleUI,
	}
	newWriters = []workload{
		{deployments, newNS, "hearthrack-controller-manager"}, {deployments, newNS, "hearthrack-provisiond"},
		{deployments, newNS, "hearthrack-updater"}, {deployments, newNS, "hearthrack-release-sync"},
		{daemonsets, kubeSystem, "hearthrack-node-tuning-agent"}, {daemonsets, kubeSystem, "hearthrack-node-updates"},
		consoleAuth, consoleUI,
	}
	// These two keep their name: installing a version replaces the other's.
	consoleAuth = workload{deployments, "cluster-control", "cluster-control-auth"}
	consoleUI   = workload{deployments, "cluster-control", "cluster-control-ui"}
)

type kind struct {
	old, new   schema.GroupVersionResource
	name       string
	namespaced bool
}

type tool struct {
	dyn    dynamic.Interface
	disco  discovery.DiscoveryInterface
	apply  bool
	backup string
	kinds  []kind
	old    map[string][]unstructured.Unstructured // by kind
	conv   converter
	quiet  bool // a rehearsal: only its errors matter
}

func (t *tool) say(format string, a ...any) {
	if !t.quiet {
		fmt.Printf(format+"\n", a...)
	}
}

func main() {
	apply := flag.Bool("apply", false, "write; without it, only say what would be written")
	backup := flag.String("backup", "", "directory the old objects are saved to (required)")
	kubeconfig := flag.String("kubeconfig", "", "path to the kubeconfig (default: KUBECONFIG, then ~/.kube/config)")
	kubeContext := flag.String("context", "", "kubeconfig context (required with -apply)")
	flag.Parse()
	steps := map[string]func(*tool, context.Context) error{"move": (*tool).move, "rollback": (*tool).rollback, "cleanup": (*tool).cleanup}
	step, ok := steps[flag.Arg(0)]
	if !ok || *backup == "" || flag.NArg() != 1 || (*apply && *kubeContext == "") {
		fmt.Fprintln(os.Stderr, "usage: migrate-from-frame -backup DIR [-context NAME] move|rollback|cleanup\n"+
			"       migrate-from-frame -backup DIR -context NAME -apply move|rollback|cleanup")
		os.Exit(2)
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = *kubeconfig
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: *kubeContext})
	cfg, err := loader.ClientConfig()
	check(err)
	cfg.QPS, cfg.Burst = 50, 100
	t := &tool{apply: *apply, backup: *backup}
	t.dyn, err = dynamic.NewForConfig(cfg)
	check(err)
	t.disco, err = discovery.NewDiscoveryClientForConfig(cfg)
	check(err)
	fmt.Println("cluster:", cfg.Host)
	ctx := context.Background()
	check(t.load(ctx))
	check(step(t, ctx))
	if !*apply {
		fmt.Println("\nDry run: nothing was written. Add -apply to do it.")
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate-from-frame:", err)
		os.Exit(1)
	}
}

// do says what is written, and writes it when asked to.
func (t *tool) do(what string, write func() error) error {
	if !t.apply {
		t.say("would %s", what)
		return nil
	}
	t.say("- %s", what)
	if err := write(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func ref(o *unstructured.Unstructured) string {
	if o.GetNamespace() == "" {
		return o.GetKind() + " " + o.GetName()
	}
	return o.GetKind() + " " + o.GetNamespace() + "/" + o.GetName()
}

func (t *tool) list(ctx context.Context, gvr schema.GroupVersionResource) ([]unstructured.Unstructured, error) {
	l, err := t.dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", gvr.Resource, err)
	}
	return l.Items, nil
}

// get returns nil when there is no such object.
func (t *tool) get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	o, err := t.dyn.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return o, err
}

func (t *tool) patch(ctx context.Context, gvr schema.GroupVersionResource, o *unstructured.Unstructured, body map[string]any) error {
	meta, _ := body["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		body["metadata"] = meta
	}
	meta["uid"] = string(o.GetUID()) // never another object of the same name
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = t.dyn.Resource(gvr).Namespace(o.GetNamespace()).Patch(ctx, o.GetName(), types.MergePatchType, b, metav1.PatchOptions{})
	return err
}

// load reads the old kinds, all their objects, and the names that change.
func (t *tool) load(ctx context.Context) error {
	t.old = map[string][]unstructured.Unstructured{}
	for oldGroup, newGroup := range groups {
		rl, err := t.disco.ServerResourcesForGroupVersion(oldGroup + "/v1beta1")
		if apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return fmt.Errorf("reading the API group %s: %w", oldGroup, err)
		}
		for _, r := range rl.APIResources {
			if strings.Contains(r.Name, "/") {
				continue
			}
			k := kind{
				old:  schema.GroupVersionResource{Group: oldGroup, Version: "v1beta1", Resource: r.Name},
				new:  schema.GroupVersionResource{Group: newGroup, Version: "v1beta1", Resource: newResource(r.Name)},
				name: r.Kind, namespaced: r.Namespaced,
			}
			t.kinds = append(t.kinds, k)
			if t.old[k.name], err = t.list(ctx, k.old); err != nil {
				return err
			}
		}
	}
	if len(t.kinds) == 0 {
		return errors.New("this cluster serves no frame.plume-labs.io kind: nothing to migrate")
	}
	slices.SortFunc(t.kinds, func(a, b kind) int { return strings.Compare(a.name, b.name) })

	t.conv.renamed = map[string]bool{}
	ss, err := t.list(ctx, secrets)
	if err != nil {
		return err
	}
	for i := range ss {
		if copied(&ss[i]) {
			t.conv.renamed[ss[i].GetName()] = strings.HasPrefix(ss[i].GetName(), "frame-")
		}
	}
	pcs, err := t.list(ctx, priorityClasses)
	if err != nil {
		return err
	}
	for _, pc := range pcs {
		if strings.HasPrefix(pc.GetName(), "frame-") {
			t.conv.renamed[pc.GetName()] = true
		}
	}
	return nil
}

// copied says which Secrets the new version needs and cannot make itself: those
// of the operator's namespace and the sign-in's, but not what cert-manager,
// Helm or Kubernetes writes.
func copied(s *unstructured.Unstructured) bool {
	typ, _, _ := unstructured.NestedString(s.Object, "type")
	if typ == string(corev1.SecretTypeServiceAccountToken) || typ == "helm.sh/release.v1" || s.GetAnnotations()["cert-manager.io/certificate-name"] != "" {
		return false
	}
	return s.GetNamespace() == oldNS || (s.GetNamespace() == "cluster-control" && strings.HasPrefix(s.GetName(), "frame-"))
}

// refusals are every reason not to start.
func (t *tool) refusals(ctx context.Context) ([]string, error) {
	var out []string
	for _, k := range t.kinds {
		crd, err := t.get(ctx, crds, "", k.old.Resource+"."+k.old.Group)
		if err != nil {
			return nil, err
		}
		if crd == nil {
			continue
		}
		stored, _, _ := unstructured.NestedStringSlice(crd.Object, "status", "storedVersions")
		if !slices.Equal(stored, []string{"v1beta1"}) {
			out = append(out, fmt.Sprintf("CRD %s may still store %v: run the old version's hack/migrate-storage-version.sh first", crd.GetName(), stored))
		}
		if served, err := t.get(ctx, crds, "", k.new.Resource+"."+k.new.Group); err != nil {
			return nil, err
		} else if served == nil {
			out = append(out, fmt.Sprintf("the new CRD %s.%s is not installed: kubectl apply -k config/crd", k.new.Resource, k.new.Group))
		}
		for i := range t.old[k.name] {
			if why := unfinished(&t.old[k.name][i]); why != "" {
				out = append(out, ref(&t.old[k.name][i])+" "+why)
			}
		}
	}
	ns, err := t.list(ctx, nodes)
	if err != nil {
		return nil, err
	}
	for i := range ns {
		if key := busyNode(ns[i].GetAnnotations()); key != "" {
			out = append(out, fmt.Sprintf("%s has work in progress: annotation %s", ref(&ns[i]), key))
		}
	}
	js, err := t.list(ctx, jobs)
	if err != nil {
		return nil, err
	}
	for i := range js {
		if _, download := js[i].GetLabels()["services.plume-labs.io/model-files"]; download && !ended(&js[i]) {
			out = append(out, ref(&js[i])+" is downloading a model: let it end")
		}
	}
	return out, nil
}

func ended(job *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(job.Object, "status", "conditions")
	return slices.ContainsFunc(conditions, func(c any) bool {
		m, _ := c.(map[string]any)
		return (m["type"] == "Complete" || m["type"] == "Failed") && m["status"] == "True"
	})
}

// every calls f on each object of each kind the cluster can list, but not the
// project's own, nor what a controller derives from another object.
func (t *tool) every(ctx context.Context, f func(schema.GroupVersionResource, *unstructured.Unstructured) error) error {
	lists, err := t.disco.ServerPreferredResources()
	if err != nil && len(lists) == 0 {
		return fmt.Errorf("listing the kinds of the cluster: %w", err)
	}
	if err != nil {
		// A group that cannot be read can hold an owned object: do not go past it.
		return fmt.Errorf("some API groups cannot be read; fix or delete their APIService first: %w", err)
	}
	derived := []string{"pods", "replicasets", "controllerrevisions", "events", "endpoints", "endpointslices", "leases", "customresourcedefinitions"}
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			return err
		}
		if _, own := groups[gv.Group]; own || strings.HasSuffix(gv.Group, "hearthrack.com") || gv.Group == "metrics.k8s.io" || gv.Group == "apiregistration.k8s.io" {
			continue
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || slices.Contains(derived, r.Name) || !slices.Contains(r.Verbs, "list") || !slices.Contains(r.Verbs, "patch") {
				continue
			}
			gvr := gv.WithResource(r.Name)
			items, err := t.list(ctx, gvr)
			if err != nil {
				return err
			}
			for i := range items {
				if items[i].GetKind() == "" {
					items[i].SetKind(r.Kind)
				}
				if gv.Group == rbacGroup && strings.HasPrefix(items[i].GetName(), "frame-") {
					continue // the old version's own: a new key would add its rules to the new roles
				}
				if err := f(gvr, &items[i]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (t *tool) kindOf(name string) (kind, bool) {
	i := slices.IndexFunc(t.kinds, func(k kind) bool { return k.name == name || newKind(k.name) == name })
	if i < 0 {
		return kind{}, false
	}
	return t.kinds[i], true
}

// owners is o's owner references with those to a from-group turned to the
// matching object of the other, and whether any was.
func (t *tool) owners(ctx context.Context, o *unstructured.Unstructured, back bool) ([]any, bool, error) {
	refs, _, _ := unstructured.NestedSlice(o.Object, "metadata", "ownerReferences")
	changed := false
	for _, r := range refs {
		m := r.(map[string]any)
		group, _, _ := strings.Cut(fmt.Sprint(m["apiVersion"]), "/")
		_, isOldGroup := groups[group]
		if (!back && !isOldGroup) || (back && !strings.HasSuffix(group, "hearthrack.com")) {
			continue
		}
		k, ok := t.kindOf(fmt.Sprint(m["kind"]))
		if back && !ok {
			continue
		}
		if !ok || skipped[k.name] != "" {
			return nil, false, fmt.Errorf("%s belongs to a %v, which has no copy: remove or keep it by hand first", ref(o), m["kind"])
		}
		gvr, name := k.new, newKind(k.name)
		if back {
			gvr, name = k.old, k.name
		}
		ns := ""
		if k.namespaced {
			ns = o.GetNamespace()
		}
		owner, err := t.get(ctx, gvr, ns, fmt.Sprint(m["name"]))
		if err != nil {
			return nil, false, err
		}
		if owner == nil && back {
			continue // made since the move: its owner stays too
		}
		changed = true
		if owner == nil {
			if !t.apply {
				continue // it would have been made just before
			}
			return nil, false, fmt.Errorf("%s belongs to %s %v, which does not exist", ref(o), name, m["name"])
		}
		m["apiVersion"], m["kind"], m["uid"] = gvr.GroupVersion().String(), name, string(owner.GetUID())
	}
	return refs, changed, nil
}

func (t *tool) stop(ctx context.Context, ws []workload) error {
	for _, w := range ws {
		o, err := t.get(ctx, w.gvr, w.ns, w.name)
		if err != nil {
			return err
		}
		if o == nil {
			continue
		}
		if w.gvr == daemonsets {
			if v, _, _ := unstructured.NestedString(o.Object, "spec", "template", "spec", "nodeSelector", stoppedKey); v != "" {
				continue
			}
			err = t.do("stop "+ref(o), func() error {
				return t.patch(ctx, w.gvr, o, map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
					"nodeSelector": map[string]any{stoppedKey: "true"}}}}})
			})
		} else {
			n, _, _ := unstructured.NestedInt64(o.Object, "spec", "replicas")
			if n == 0 {
				continue
			}
			err = t.do(fmt.Sprintf("stop %s (%d replicas)", ref(o), n), func() error {
				return t.patch(ctx, w.gvr, o, map[string]any{
					"metadata": map[string]any{"annotations": map[string]any{stoppedKey: fmt.Sprint(n)}},
					"spec":     map[string]any{"replicas": 0},
				})
			})
		}
		if err != nil {
			return err
		}
	}
	if !t.apply {
		return nil
	}
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
		left, err := t.running(ctx, ws)
		if err != nil {
			return err
		}
		if left == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is still running. If its node is down for good, run this again after:\n"+
				"  kubectl -n %s delete pod %s --force --grace-period=0", ref(left), left.GetNamespace(), left.GetName())
		}
	}
}

// running is one pod of ws that can still write, nil without one. An agent being
// deleted on a node that does not answer is not waited for: its kubelet never
// confirms, and it stops the pod before anything else if the node comes back.
func (t *tool) running(ctx context.Context, ws []workload) (*unstructured.Unstructured, error) {
	for _, w := range ws {
		o, err := t.get(ctx, w.gvr, w.ns, w.name)
		if err != nil {
			return nil, err
		}
		if o == nil {
			continue
		}
		sel, _, _ := unstructured.NestedStringMap(o.Object, "spec", "selector", "matchLabels")
		l, err := t.dyn.Resource(pods).Namespace(w.ns).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: sel})})
		if err != nil {
			return nil, err
		}
		for i := range l.Items {
			p := &l.Items[i]
			if w.gvr == daemonsets && p.GetDeletionTimestamp() != nil {
				name, _, _ := unstructured.NestedString(p.Object, "spec", "nodeName")
				silent, err := t.nodeSilent(ctx, name)
				if err != nil {
					return nil, err
				}
				if silent {
					t.say("note: %s is stuck on %s, which does not answer: not waited for", ref(p), name)
					continue
				}
			}
			return p, nil
		}
	}
	return nil, nil
}

// nodeSilent says whether a node is gone, or its kubelet has stopped answering
// (Unknown). One that says it is not ready still answers, and still ends its pods.
func (t *tool) nodeSilent(ctx context.Context, name string) (bool, error) {
	n, err := t.get(ctx, nodes, "", name)
	if err != nil || n == nil {
		return n == nil, err
	}
	conditions, _, _ := unstructured.NestedSlice(n.Object, "status", "conditions")
	return slices.ContainsFunc(conditions, func(c any) bool {
		m, _ := c.(map[string]any)
		return m["type"] == "Ready" && m["status"] == "Unknown"
	}), nil
}

// stopped says whether a writer of ws is as stop leaves it. Not the console nor the
// sign-in: they keep the mark when another version's manifests are applied.
func (t *tool) stopped(ctx context.Context, ws []workload) (bool, error) {
	for _, w := range ws {
		o, err := t.get(ctx, w.gvr, w.ns, w.name)
		if err != nil {
			return false, err
		}
		if o == nil || w == consoleAuth || w == consoleUI {
			continue
		}
		pin, _, _ := unstructured.NestedString(o.Object, "spec", "template", "spec", "nodeSelector", stoppedKey)
		if pin != "" || o.GetAnnotations()[stoppedKey] != "" {
			return true, nil
		}
	}
	return false, nil
}

// start brings back what stop stopped. The console and the sign-in only when
// asked: another version's manifests may have replaced them since.
func (t *tool) start(ctx context.Context, ws []workload, console bool) error {
	for _, w := range ws {
		o, err := t.get(ctx, w.gvr, w.ns, w.name)
		if err != nil {
			return err
		}
		if o == nil || (!console && (w == consoleAuth || w == consoleUI)) {
			continue
		}
		body := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"nodeSelector": map[string]any{stoppedKey: nil}}}}}
		if v, _, _ := unstructured.NestedString(o.Object, "spec", "template", "spec", "nodeSelector", stoppedKey); w.gvr == daemonsets && v == "" {
			continue
		}
		if w.gvr == deployments {
			n := json.Number(o.GetAnnotations()[stoppedKey])
			if n == "" {
				continue
			}
			body = map[string]any{"metadata": map[string]any{"annotations": map[string]any{stoppedKey: nil}}, "spec": map[string]any{"replicas": n}}
		}
		if err := t.do("start "+ref(o), func() error { return t.patch(ctx, w.gvr, o, body) }); err != nil {
			return err
		}
	}
	return nil
}

// cleanupKey, on the namespace kube-system, says a cleanup has begun and is not
// over: the old keys may be gone, so nothing but a cleanup can follow. It is in the
// cluster because a backup directory can be lost.
const cleanupKey = "hearthrack.com/frame-cleanup-begun"

func (t *tool) cleanupBegun(ctx context.Context) (bool, error) {
	ks, err := t.get(ctx, namespaces, "", kubeSystem)
	return ks != nil && ks.GetAnnotations()[cleanupKey] != "", err
}

func (t *tool) refuseOnceCleaning(ctx context.Context) error {
	if begun, err := t.cleanupBegun(ctx); err != nil || !begun {
		return err
	}
	return errors.New("a cleanup has begun, there is no way back: run cleanup again to finish it")
}

func (t *tool) markCleaning(ctx context.Context, value any) error {
	if !t.apply {
		return nil
	}
	ks, err := t.get(ctx, namespaces, "", kubeSystem)
	if err != nil {
		return err
	}
	return t.patch(ctx, namespaces, ks, map[string]any{"metadata": map[string]any{"annotations": map[string]any{cleanupKey: value}}})
}

// clusterFile holds the UID of the cluster a backup is of.
const clusterFile = "cluster"

// ownBackup refuses the backup of another cluster. With create, an empty
// directory becomes this one's.
func (t *tool) ownBackup(ctx context.Context, create bool) error {
	ks, err := t.get(ctx, namespaces, "", kubeSystem)
	if err != nil {
		return err
	}
	if ks == nil {
		return errors.New("no namespace kube-system: cannot tell which cluster this is")
	}
	path := filepath.Join(t.backup, clusterFile)
	b, err := os.ReadFile(path)
	switch {
	case err == nil && string(b) == string(ks.GetUID()):
		return nil
	case err == nil:
		return fmt.Errorf("%s is the backup of another cluster", t.backup)
	case !errors.Is(err, os.ErrNotExist):
		return err
	case !create:
		return fmt.Errorf("%s is not a backup made by move; if that one is lost, rollback works without it, then move makes another", t.backup)
	}
	if files, err := os.ReadDir(t.backup); err == nil && len(files) > 0 {
		return fmt.Errorf("%s is not empty and is not a backup of this cluster: name a fresh directory", t.backup)
	}
	return t.do("make the backup directory "+t.backup, func() error {
		if err := os.MkdirAll(t.backup, 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(ks.GetUID()), 0o600)
	})
}

func (t *tool) saved(name string) ([]unstructured.Unstructured, error) {
	b, err := os.ReadFile(filepath.Join(t.backup, name+".json"))
	if err != nil {
		return nil, err
	}
	var l unstructured.UnstructuredList
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("reading the backup %s: %w", name, err)
	}
	return l.Items, nil
}

// covered says whether the backup name holds each of items as it is now.
func (t *tool) covered(name string, items []unstructured.Unstructured) error {
	have, err := t.saved(name)
	if err != nil {
		return err
	}
	for i := range items {
		if !slices.ContainsFunc(have, func(h unstructured.Unstructured) bool {
			return h.GetUID() == items[i].GetUID() && content(&h) == content(&items[i])
		}) {
			return fmt.Errorf("the backup %s does not hold %s as it is now", filepath.Join(t.backup, name+".json"), ref(&items[i]))
		}
	}
	return nil
}

// save writes objects to the backup directory, readable by its owner alone:
// accounts carry their password hash. A file from a run cut short is kept, if it
// still says what the cluster does.
func (t *tool) save(name string, items []unstructured.Unstructured) error {
	if err := t.covered(name, items); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: name a fresh directory", err)
	}
	path := filepath.Join(t.backup, name+".json")
	return t.do(fmt.Sprintf("save %d object(s) to %s", len(items), path), func() error {
		if err := os.MkdirAll(t.backup, 0o700); err != nil {
			return err
		}
		l := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "v1", "kind": "List"}, Items: items}
		b, err := json.MarshalIndent(l.UnstructuredContent(), "", " ")
		if err != nil {
			return err
		}
		tmp := path + ".partial"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
		return t.covered(name, items) // read back: it is what a deletion will rest on
	})
}

func backupName(k kind) string { return k.old.Resource + "." + k.old.Group }

func (t *tool) webhooks(ctx context.Context, prefix string) (map[schema.GroupVersionResource]*unstructured.Unstructured, error) {
	out := map[schema.GroupVersionResource]*unstructured.Unstructured{}
	for gvr, name := range map[schema.GroupVersionResource]string{mutating: prefix + "-mutating-webhook-configuration", validating: prefix + "-validating-webhook-configuration"} {
		o, err := t.get(ctx, gvr, "", name)
		if err != nil {
			return nil, err
		}
		if o != nil {
			out[gvr] = o
		}
	}
	return out, nil
}

// unhook deletes webhooks whose manager is stopped: nothing answers them, and
// they refuse every write they cover.
func (t *tool) unhook(ctx context.Context, hooks map[schema.GroupVersionResource]*unstructured.Unstructured) error {
	for gvr, o := range hooks {
		if err := t.do("delete "+ref(o), func() error { return t.dyn.Resource(gvr).Delete(ctx, o.GetName(), metav1.DeleteOptions{}) }); err != nil {
			return err
		}
	}
	return nil
}

// refuse prints why a step cannot start; with -apply, that ends it.
func (t *tool) refuse(why []string) error {
	if len(why) == 0 {
		return nil
	}
	fmt.Println("Not possible yet:\n -", strings.Join(why, "\n - "))
	if t.apply {
		return errors.New("nothing was written")
	}
	return nil
}

func (t *tool) move(ctx context.Context) error {
	if err := t.refuseOnceCleaning(ctx); err != nil {
		return err
	}
	if o, err := t.get(ctx, deployments, newNS, "hearthrack-controller-manager"); err != nil {
		return err
	} else if n, _, _ := unstructured.NestedInt64(mapOf(o), "spec", "replicas"); n > 0 {
		return errors.New("the new manager already runs: its copies are live, and a move would write over them")
	}
	why, err := t.refusals(ctx)
	if err != nil {
		return err
	}
	if err := t.refuse(why); err != nil {
		return err
	}
	if t.apply {
		// A rehearsal, so that a conflict is found while the old version still runs.
		t.apply, t.quiet = false, true
		err := t.carry(ctx)
		t.apply, t.quiet = true, false
		if err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
	}
	if err := t.ownBackup(ctx, true); err != nil {
		return err
	}

	fmt.Println("\n# Stop what writes")
	if err := t.stop(ctx, oldWriters); err != nil {
		return err
	}
	// What the writers stored last is what must be copied, and what they began last must be over.
	t.kinds = nil
	if err := t.load(ctx); err != nil {
		return err
	}
	if t.apply {
		if why, err = t.refusals(ctx); err != nil {
			return err
		}
		if len(why) > 0 {
			fmt.Println("Begun while it was stopping:\n -", strings.Join(why, "\n - "))
			if err := t.start(ctx, oldWriters, true); err != nil {
				return err
			}
			return errors.New("nothing was copied, and the old version runs again")
		}
	}

	fmt.Println("\n# Save")
	for _, k := range t.kinds {
		if err := t.save(backupName(k), t.old[k.name]); err != nil {
			return err
		}
	}
	hooks, err := t.webhooks(ctx, "frame")
	if err != nil {
		return err
	}
	for gvr, o := range hooks {
		if err := t.save(gvr.Resource, []unstructured.Unstructured{*o}); err != nil {
			return err
		}
	}
	if err := t.unhook(ctx, hooks); err != nil {
		return err
	}
	if err := t.carry(ctx); err != nil {
		return err
	}
	// A rollback pinned the new agents to no node, and applying their manifests again
	// keeps a selector they do not know.
	agents := slices.DeleteFunc(slices.Clone(newWriters), func(w workload) bool { return w.gvr != daemonsets })
	if err := t.start(ctx, agents, false); err != nil {
		return err
	}
	return t.leftovers(ctx)
}

// carry copies the objects, then gives the copies what the old ones own.
func (t *tool) carry(ctx context.Context) error {
	t.say("\n# Copy")
	if o, err := t.get(ctx, namespaces, "", newNS); err != nil {
		return err
	} else if o == nil {
		if err := t.do("create Namespace "+newNS, func() error {
			ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": newNS}}}
			_, err := t.dyn.Resource(namespaces).Create(ctx, ns, metav1.CreateOptions{})
			return err
		}); err != nil {
			return err
		}
	}
	for _, k := range t.kinds {
		for i := range t.old[k.name] {
			if err := t.copyCR(ctx, k, &t.old[k.name][i]); err != nil {
				return err
			}
		}
	}
	for _, step := range []func(context.Context) error{t.copySecrets, t.copyPriorityClasses, t.copyBindings, t.reportRoles} {
		if err := step(ctx); err != nil {
			return err
		}
	}

	t.say("\n# Keys and owners")
	return t.every(ctx, func(gvr schema.GroupVersionResource, o *unstructured.Unstructured) error {
		if o.GetNamespace() == oldNS || o.GetNamespace() == newNS || (gvr == namespaces && o.GetName() == oldNS) {
			return nil
		}
		meta, what := map[string]any{}, []string{}
		for field, in := range map[string]map[string]string{"labels": o.GetLabels(), "annotations": o.GetAnnotations()} {
			m := t.conv.twins(in)
			if len(m) > 0 {
				meta[field], what = m, append(what, fmt.Sprintf("%s %v", field, keys(m)))
			}
			for _, k := range alone(in) {
				if _, handled := m[k]; !handled {
					t.say("note: %s has %s=%s and no old key beside it: left as it is", ref(o), k, in[k])
				}
			}
		}
		refs, changed, err := t.owners(ctx, o, false)
		if err != nil {
			return err
		}
		if changed {
			meta["ownerReferences"], what = refs, append(what, "owner")
			meta["resourceVersion"] = o.GetResourceVersion() // the list is replaced whole
		}
		if len(what) == 0 {
			return nil
		}
		slices.Sort(what)
		return t.do(fmt.Sprintf("update %s: %s", ref(o), strings.Join(what, ", ")), func() error {
			return t.patch(ctx, gvr, o, map[string]any{"metadata": meta})
		})
	})
}

// leftovers lists what stays in the old namespace and goes with it: all but the
// copied Secrets and what Kubernetes puts in every namespace.
func (t *tool) leftovers(ctx context.Context) error {
	fmt.Printf("\n# In %s, copied nowhere: deleting the namespace deletes them\n", oldNS)
	return t.every(ctx, func(gvr schema.GroupVersionResource, o *unstructured.Unstructured) error {
		standard := o.GetName() == "kube-root-ca.crt" || (o.GetKind() == "ServiceAccount" && o.GetName() == "default")
		if o.GetNamespace() == oldNS && !standard && (gvr != secrets || !copied(o)) {
			fmt.Println(" ", ref(o))
		}
		return nil
	})
}

func mapOf(o *unstructured.Unstructured) map[string]any {
	if o == nil {
		return nil
	}
	return o.Object
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (t *tool) copyCR(ctx context.Context, k kind, old *unstructured.Unstructured) error {
	if why := skipped[k.name]; why != "" {
		t.say("skip %s: %s", ref(old), why)
		return nil
	}
	want, status := t.conv.copyOf(old)
	client := t.dyn.Resource(k.new).Namespace(want.GetNamespace())
	have, err := t.get(ctx, k.new, want.GetNamespace(), want.GetName())
	if err != nil && t.apply {
		return err
	}
	if have != nil {
		switch have.GetAnnotations()[markAnnotation] {
		case string(old.GetUID()):
			if was := have.GetAnnotations()[contentAnnotation]; was != "" && was != content(old) {
				return fmt.Errorf("%s has changed since it was copied: run rollback, then move again", ref(old))
			}
			return t.markMoved(ctx, k, old, have)
		case markPending:
		default:
			return fmt.Errorf("%s exists and is not a copy of %s", ref(have), ref(old))
		}
	}
	return t.do("create "+ref(want), func() error {
		if have == nil {
			if have, err = client.Create(ctx, want, metav1.CreateOptions{}); err != nil {
				return err
			}
		}
		if len(status) > 0 {
			have.Object["status"] = status
			if have, err = client.UpdateStatus(ctx, have, metav1.UpdateOptions{}); err != nil {
				return fmt.Errorf("writing its status: %w", err)
			}
		}
		if err := t.patch(ctx, k.new, have, map[string]any{"metadata": map[string]any{"annotations": map[string]any{
			markAnnotation: string(old.GetUID()), contentAnnotation: content(old)}}}); err != nil {
			return err
		}
		return t.markMoved(ctx, k, old, have)
	})
}

func (t *tool) markMoved(ctx context.Context, k kind, old, made *unstructured.Unstructured) error {
	if !t.apply || old.GetAnnotations()[movedAnnotation] == string(made.GetUID()) {
		return nil
	}
	return t.patch(ctx, k.old, old, map[string]any{"metadata": map[string]any{"annotations": map[string]any{movedAnnotation: string(made.GetUID())}}})
}

func (t *tool) copySecrets(ctx context.Context) error {
	ss, err := t.list(ctx, secrets)
	if err != nil {
		return err
	}
	for i := range ss {
		s := &ss[i]
		if !copied(s) {
			continue
		}
		c := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "type": s.Object["type"], "data": s.Object["data"]}}
		c.SetNamespace(newNamespace(s.GetNamespace()))
		c.SetName(newName(s.GetName()))
		c.SetLabels(t.conv.meta(s.GetLabels()))
		annotations := t.conv.meta(s.GetAnnotations())
		annotations[markAnnotation] = string(s.GetUID())
		c.SetAnnotations(annotations)
		refs, _, err := t.ownersOfCopy(ctx, s)
		if err != nil {
			return err
		}
		if err := t.createOnce(ctx, secrets, c, refs); err != nil {
			return err
		}
	}
	return nil
}

// ownersOfCopy is for a copy that lands in the new namespace, where its owner did.
func (t *tool) ownersOfCopy(ctx context.Context, s *unstructured.Unstructured) ([]any, bool, error) {
	moved := s.DeepCopy()
	moved.SetNamespace(newNamespace(s.GetNamespace()))
	refs, changed, err := t.owners(ctx, moved, false)
	if !changed {
		return nil, false, err // any other owner stays in the old namespace
	}
	return refs, changed, err
}

// createOnce leaves an object that exists alone if it says the same. If not, a
// Secret or a class ends the move: the new version would run on the wrong one. A
// binding is the site's to settle, and is only said.
func (t *tool) createOnce(ctx context.Context, gvr schema.GroupVersionResource, o *unstructured.Unstructured, owners []any) error {
	have, err := t.get(ctx, gvr, o.GetNamespace(), o.GetName())
	if err != nil {
		return err
	}
	if have != nil {
		for _, f := range []string{"type", "data", "value", "subjects", "roleRef", "rules"} {
			if a, b := asJSON(have.Object[f]), asJSON(o.Object[f]); a != b {
				if gvr.Group == rbacGroup {
					t.say("note: %s exists with other %s than the old one: left as it is", ref(have), f)
					return nil
				}
				return fmt.Errorf("%s exists, and its %s is not that of the one it replaces: delete it if it is stale", ref(have), f)
			}
		}
		return nil
	}
	if len(owners) > 0 {
		if err := unstructured.SetNestedSlice(o.Object, owners, "metadata", "ownerReferences"); err != nil {
			return err
		}
	}
	return t.do("create "+ref(o), func() error {
		_, err := t.dyn.Resource(gvr).Namespace(o.GetNamespace()).Create(ctx, o, metav1.CreateOptions{})
		return err
	})
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// copyPriorityClasses makes the new classes. The old ones stay: a pod template
// that names a class that is gone makes no pod.
func (t *tool) copyPriorityClasses(ctx context.Context) error {
	pcs, err := t.list(ctx, priorityClasses)
	if err != nil {
		return err
	}
	for i := range pcs {
		pc := pcs[i].DeepCopy()
		if !strings.HasPrefix(pc.GetName(), "frame-") {
			continue
		}
		delete(pc.Object, "metadata")
		pc.SetName(newName(pcs[i].GetName()))
		pc.SetLabels(t.conv.meta(pcs[i].GetLabels()))
		pc.SetAnnotations(t.conv.meta(pcs[i].GetAnnotations()))
		if v, _, _ := unstructured.NestedBool(pc.Object, "globalDefault"); v {
			return fmt.Errorf("%s is the cluster's default class; there can be only one: unset it first", ref(&pcs[i]))
		}
		if err := t.createOnce(ctx, priorityClasses, pc, nil); err != nil {
			return err
		}
	}
	return nil
}

// copyBindings gives the new manager and the new groups of people what a site
// gave the old ones, in every namespace but the operator's, whose own manifests
// bring theirs.
func (t *tool) copyBindings(ctx context.Context) error {
	wanted := map[string]bool{} // the Roles that go with a copied binding
	for _, gvr := range []schema.GroupVersionResource{clusterBindings, roleBindings} {
		items, err := t.list(ctx, gvr)
		if err != nil {
			return err
		}
		for i := range items {
			o := &items[i]
			if o.GetNamespace() == oldNS || o.GetNamespace() == newNS {
				continue
			}
			subjects, _, _ := unstructured.NestedSlice(o.Object, "subjects")
			var all, missing []any
			moved := false
			for _, s := range subjects {
				n, changed := newSubject(s.(map[string]any))
				all, moved = append(all, n), moved || changed
				if changed && !slices.ContainsFunc(subjects, func(h any) bool { return reflect.DeepEqual(h, any(n)) }) {
					missing = append(missing, n)
				}
			}
			if !moved {
				continue
			}
			roleRef, _ := o.Object["roleRef"].(map[string]any)
			role := fmt.Sprint(roleRef["name"])
			ours := strings.HasPrefix(o.GetName(), "frame-")
			if gvr == clusterBindings && ours {
				if o.GetLabels()["app.kubernetes.io/name"] != "frame" {
					t.say("note: %s is left to the new version's manifests; if it is yours, make its twin", ref(o))
				}
				continue
			}
			if !ours && !strings.HasPrefix(role, "frame-") {
				// The role is the site's: the new accounts join the old ones in the binding.
				if len(missing) == 0 {
					continue
				}
				if err := t.do("update "+ref(o)+": subjects", func() error {
					return t.patch(ctx, gvr, o, map[string]any{"subjects": append(subjects, missing...)})
				}); err != nil {
					return err
				}
				continue
			}
			// A binding cannot change role, and the old role knows only the old kinds.
			c := &unstructured.Unstructured{Object: map[string]any{"apiVersion": o.GetAPIVersion(), "kind": o.GetKind(), "subjects": all,
				"roleRef": map[string]any{"apiGroup": roleRef["apiGroup"], "kind": roleRef["kind"], "name": newRole(role)}}}
			c.SetNamespace(o.GetNamespace())
			c.SetName(newRole(o.GetName()))
			if !ours {
				c.SetName(o.GetName() + "-hearthrack")
			}
			c.SetLabels(t.conv.meta(o.GetLabels()))
			if roleRef["kind"] == "Role" {
				wanted[o.GetNamespace()+"/"+role] = true
			}
			if err := t.createOnce(ctx, gvr, c, nil); err != nil {
				return err
			}
		}
	}
	items, err := t.list(ctx, roles)
	if err != nil {
		return err
	}
	for i := range items {
		o := &items[i]
		if !strings.HasPrefix(o.GetName(), "frame-") || !wanted[o.GetNamespace()+"/"+o.GetName()] {
			continue
		}
		c := &unstructured.Unstructured{Object: map[string]any{"apiVersion": o.GetAPIVersion(), "kind": o.GetKind(), "rules": t.newRules(o)}}
		c.SetNamespace(o.GetNamespace())
		c.SetName(newRole(o.GetName()))
		c.SetLabels(t.conv.meta(o.GetLabels()))
		if err := t.createOnce(ctx, roles, c, nil); err != nil {
			return err
		}
	}
	return nil
}

// newRules turn the kinds a role is on. Its resourceNames are the site's: only
// those this tool renames change.
func (t *tool) newRules(o *unstructured.Unstructured) any {
	rules, _ := t.conv.value(o.Object["rules"]).([]any)
	for _, r := range rules {
		m, _ := r.(map[string]any)
		if groupsOf, _ := m["apiGroups"].([]any); slices.ContainsFunc(groupsOf, func(g any) bool { return isNewKey(fmt.Sprint(g)) }) {
			resources, _ := m["resources"].([]any)
			for i := range resources {
				resources[i] = newResource(fmt.Sprint(resources[i]))
			}
		}
	}
	return rules
}

// reportRoles says which of a site's own roles name the old kinds: only the site
// knows who should have the new ones.
func (t *tool) reportRoles(ctx context.Context) error {
	for _, gvr := range []schema.GroupVersionResource{clusterRoles, roles} {
		items, err := t.list(ctx, gvr)
		if err != nil {
			return err
		}
		for i := range items {
			if o := &items[i]; o.GetNamespace() != oldNS && !strings.HasPrefix(o.GetName(), "frame-") && isOld(asJSON(o.Object["rules"])) &&
				!strings.Contains(asJSON(o.Object["rules"]), "hearthrack.com") {
				t.say("note: %s gives rights on the old kinds: give it the new ones too", ref(o))
			}
		}
	}
	return nil
}

// orphans are the copies whose old object is gone: a cleanup has begun, and they
// are all that is left. It counts the copies too.
func (t *tool) orphans(ctx context.Context) (out []string, copies int, err error) {
	for oldGroup, newGroup := range groups {
		rl, err := t.disco.ServerResourcesForGroupVersion(newGroup + "/v1beta1")
		served := []string{}
		if err == nil {
			for _, r := range rl.APIResources {
				if !strings.Contains(r.Name, "/") {
					served = append(served, r.Name)
				}
			}
		} else if !apierrors.IsNotFound(err) {
			return nil, 0, err
		}
		for _, k := range t.kinds {
			if k.new.Group == newGroup && !slices.Contains(served, k.new.Resource) {
				served = append(served, k.new.Resource)
			}
		}
		for _, resource := range served {
			items, err := t.list(ctx, schema.GroupVersionResource{Group: newGroup, Version: "v1beta1", Resource: resource})
			if apierrors.IsNotFound(err) {
				continue
			} else if err != nil {
				return nil, 0, err
			}
			from := schema.GroupVersionResource{Group: oldGroup, Version: "v1beta1", Resource: resource}
			if rest, ok := strings.CutPrefix(resource, "hearth"); ok {
				from.Resource = "frame" + rest
			}
			for i := range items {
				mark := items[i].GetAnnotations()[markAnnotation]
				if mark == "" {
					continue
				}
				copies++
				old, err := t.source(ctx, from, &items[i])
				if err != nil {
					return nil, 0, err
				}
				if old == nil || (mark != markPending && string(old.GetUID()) != mark) {
					out = append(out, ref(&items[i])+" is all that is left: the object it was copied from is gone")
				}
			}
		}
	}
	return out, copies, nil
}

// source is the object of the same name in the old group, nil without one.
func (t *tool) source(ctx context.Context, gvr schema.GroupVersionResource, made *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	for _, ns := range []string{made.GetNamespace(), oldNS} {
		if ns == newNS || (ns == oldNS && made.GetNamespace() != newNS) {
			continue
		}
		return t.get(ctx, gvr, ns, made.GetName())
	}
	return nil, nil
}

// copiedSecrets are the Secrets move made whose original is still there.
func (t *tool) copiedSecrets(ctx context.Context) (made []unstructured.Unstructured, orphans []string, err error) {
	ss, err := t.list(ctx, secrets)
	if err != nil {
		return nil, nil, err
	}
	for i := range ss {
		mark := ss[i].GetAnnotations()[markAnnotation]
		if mark == "" {
			continue
		}
		if slices.ContainsFunc(ss, func(s unstructured.Unstructured) bool { return string(s.GetUID()) == mark }) {
			made = append(made, ss[i])
		} else {
			orphans = append(orphans, ref(&ss[i])+" is all that is left: the Secret it was copied from is gone")
		}
	}
	return made, orphans, nil
}

// nolint:gocyclo // every refusal first, then the way back, in the order that loses nothing
func (t *tool) rollback(ctx context.Context) error {
	if err := t.refuseOnceCleaning(ctx); err != nil {
		return err
	}
	why, copies, err := t.orphans(ctx)
	if err != nil {
		return err
	}
	made, alone, err := t.copiedSecrets(ctx)
	if err != nil {
		return err
	}
	if err := t.refuse(append(why, alone...)); err != nil {
		return fmt.Errorf("a cleanup has begun, there is no way back: %w", err)
	}
	// Going back stops the console: not on a cluster with nothing to go back from.
	halted, err := t.stopped(ctx, oldWriters)
	if err != nil {
		return err
	}
	if copies == 0 && len(made) == 0 && !halted {
		return errors.New("nothing to roll back: no copy here, and the old version is not stopped")
	}
	// The way back rests on the originals, all there. The backup only adds the webhooks.
	_, err = os.Stat(t.backup)
	lost := errors.Is(err, os.ErrNotExist)
	if lost {
		fmt.Printf("note: no directory %s: going back without it\n", t.backup)
	} else if err := t.ownBackup(ctx, false); err != nil {
		return err
	}

	fmt.Println("\n# Stop what writes")
	if err := t.stop(ctx, newWriters); err != nil {
		return err
	}

	hooks, err := t.webhooks(ctx, "hearthrack")
	if err != nil {
		return err
	}
	if err := t.unhook(ctx, hooks); err != nil {
		return err
	}

	fmt.Println("\n# Owners, before anything is deleted")
	if err := t.every(ctx, func(gvr schema.GroupVersionResource, o *unstructured.Unstructured) error {
		if o.GetNamespace() == newNS {
			return nil
		}
		refs, changed, err := t.owners(ctx, o, true)
		if err != nil || !changed {
			return err
		}
		return t.do("update "+ref(o)+": owner", func() error {
			return t.patch(ctx, gvr, o, map[string]any{"metadata": map[string]any{"ownerReferences": refs, "resourceVersion": o.GetResourceVersion()}})
		})
	}); err != nil {
		return err
	}

	// The new keys stay: harmless, and the old version does not read them.
	fmt.Println("\n# Delete the copies")
	for _, k := range t.kinds {
		if skipped[k.name] != "" {
			continue
		}
		// First: an old object that says it moved, with no copy, passes for one deleted on purpose.
		for i := range t.old[k.name] {
			o := &t.old[k.name][i]
			if o.GetAnnotations()[movedAnnotation] == "" || !t.apply {
				continue
			}
			if err := t.patch(ctx, k.old, o, map[string]any{"metadata": map[string]any{"annotations": map[string]any{movedAnnotation: nil}}}); err != nil {
				return err
			}
		}
		items, err := t.list(ctx, k.new)
		if err != nil {
			return err
		}
		for i := range items {
			if items[i].GetAnnotations()[markAnnotation] == "" {
				fmt.Printf("keep %s: made since, it has no old object\n", ref(&items[i]))
				continue
			}
			if err := t.drop(ctx, k.new, &items[i]); err != nil {
				return err
			}
		}
	}

	for i := range made {
		if err := t.do("delete "+ref(&made[i])+", a copy", func() error {
			uid := made[i].GetUID()
			return t.dyn.Resource(secrets).Namespace(made[i].GetNamespace()).Delete(ctx, made[i].GetName(),
				metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
		}); err != nil {
			return err
		}
	}

	fmt.Println("\n# Bring the old version back")
	for _, gvr := range []schema.GroupVersionResource{mutating, validating} {
		hooks, err := t.saved(gvr.Resource)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Printf("note: no %s in the backup: the old version's manifests bring them back\n", gvr.Resource)
			continue
		} else if err != nil {
			return err
		}
		for i := range hooks {
			o := hooks[i].DeepCopy()
			delete(o.Object, "metadata")
			o.SetName(hooks[i].GetName())
			o.SetLabels(hooks[i].GetLabels())
			o.SetAnnotations(hooks[i].GetAnnotations())
			if err := t.createOnce(ctx, gvr, o, nil); err != nil {
				return err
			}
		}
	}
	if err := t.start(ctx, oldWriters, false); err != nil {
		return err
	}
	if lost {
		// nothing to set aside
	} else if err := t.do("rename "+t.backup+": another move needs a fresh one", func() error {
		return os.Rename(t.backup, fmt.Sprintf("%s-rolled-back-%d", filepath.Clean(t.backup), time.Now().Unix()))
	}); err != nil {
		return err
	}
	fmt.Println("\nThe console and the sign-in (cluster-control) are stopped: apply the old version's manifests to bring them back.")
	return nil
}

// drop deletes one custom object and nothing it owns, without its controller's
// farewell.
func (t *tool) drop(ctx context.Context, gvr schema.GroupVersionResource, o *unstructured.Unstructured) error {
	return t.do("delete "+ref(o)+", alone", func() error {
		if len(o.GetFinalizers()) > 0 {
			if err := t.patch(ctx, gvr, o, map[string]any{"metadata": map[string]any{"finalizers": nil}}); err != nil {
				return err
			}
		}
		orphan, uid := metav1.DeletePropagationOrphan, o.GetUID()
		err := t.dyn.Resource(gvr).Namespace(o.GetNamespace()).Delete(ctx, o.GetName(), metav1.DeleteOptions{PropagationPolicy: &orphan, Preconditions: &metav1.Preconditions{UID: &uid}})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	})
}

// nolint:gocyclo // every refusal first, then the deletions
func (t *tool) cleanup(ctx context.Context) error {
	o, err := t.get(ctx, deployments, newNS, "hearthrack-controller-manager")
	if err != nil {
		return err
	}
	if n, _, _ := unstructured.NestedInt64(mapOf(o), "status", "availableReplicas"); n == 0 {
		return errors.New("the new manager is not running: install the new version and check it first")
	}
	begun, err := t.cleanupBegun(ctx)
	if err != nil {
		return err
	}
	// Once begun, a cleanup was sure of its backup. If that is lost since, there is no
	// other way than on: what is left is saved again, then goes through the same checks.
	_, err = os.Stat(t.backup)
	again := begun && errors.Is(err, os.ErrNotExist)
	if err := t.ownBackup(ctx, again); err != nil {
		if begun {
			return fmt.Errorf("%w. A cleanup has begun: if its backup is lost, name a directory that does not exist, "+
				"and what is left is saved there first", err)
		}
		return err
	}
	if again {
		for _, k := range t.kinds {
			if err := t.save(backupName(k), t.old[k.name]); err != nil {
				return err
			}
		}
	}

	// Everything that is not safe to delete, or still held by the old names, before the first deletion.
	var held []string
	for _, k := range t.kinds {
		for i := range t.old[k.name] {
			old := &t.old[k.name][i]
			if again && !t.apply {
				// it would have been saved just before
			} else if err := t.covered(backupName(k), []unstructured.Unstructured{*old}); err != nil {
				held = append(held, err.Error())
			}
			if skipped[k.name] != "" {
				continue
			}
			c, err := t.get(ctx, k.new, newNamespace(old.GetNamespace()), old.GetName())
			if err != nil {
				return err
			}
			switch {
			case c == nil && old.GetAnnotations()[movedAnnotation] == "":
				held = append(held, ref(old)+" was never copied: made since the move?")
			case c == nil:
				fmt.Printf("note: the copy of %s was deleted since\n", ref(old))
			case c.GetAnnotations()[markAnnotation] != string(old.GetUID()) && old.GetAnnotations()[movedAnnotation] == "":
				held = append(held, ref(old)+" has no finished copy")
			}
		}
	}
	ss, err := t.list(ctx, secrets)
	if err != nil {
		return err
	}
	for i := range ss {
		if !copied(&ss[i]) {
			continue
		}
		c, err := t.get(ctx, secrets, newNamespace(ss[i].GetNamespace()), newName(ss[i].GetName()))
		if err != nil {
			return err
		}
		if c == nil {
			held = append(held, ref(&ss[i])+" has no copy: make one, or delete it if nothing needs it")
		}
	}
	type edit struct {
		gvr  schema.GroupVersionResource
		o    *unstructured.Unstructured
		meta map[string]any
	}
	var edits []edit
	if err := t.every(ctx, func(gvr schema.GroupVersionResource, o *unstructured.Unstructured) error {
		if o.GetNamespace() == oldNS || (gvr == namespaces && o.GetName() == oldNS) {
			return nil
		}
		for _, r := range o.GetOwnerReferences() {
			if group, _, _ := strings.Cut(r.APIVersion, "/"); groups[group] != "" {
				held = append(held, fmt.Sprintf("%s belongs to %s %s: it would be deleted with it", ref(o), r.Kind, r.Name))
			}
		}
		// What is finished makes no more pods, and what goes with the old version may name it.
		if gvr.Group != rbacGroup && !slices.Contains([]string{"jobs", "workflows", "podgroups"}, gvr.Resource) &&
			(gvr != quotas || !slices.Contains(oldQuotas, o.GetName())) {
			// An annotation on a pod template selects nothing, and taking it off would restart the pods.
			unstructured.RemoveNestedField(o.Object, "spec", "template", "metadata", "annotations")
			body, _ := json.Marshal(o.Object["spec"])
			if isOld(string(body)) || strings.Contains(string(body), `"priorityClassName":"frame-`) {
				held = append(held, ref(o)+" still names an old label, group or priority class in its spec")
			}
		}
		meta := map[string]any{}
		for field, in := range map[string]map[string]string{"labels": o.GetLabels(), "annotations": o.GetAnnotations()} {
			m := map[string]any{}
			for k := range in {
				if isOld(k) {
					m[k] = nil
				}
			}
			if len(m) > 0 {
				meta[field] = m
			}
		}
		if len(meta) > 0 {
			edits = append(edits, edit{gvr, o, meta})
		}
		return nil
	}); err != nil {
		return err
	}
	if err := t.refuse(held); err != nil {
		return err
	}

	if err := t.markCleaning(ctx, "true"); err != nil {
		return err
	}
	// First: a run cut short once the kinds are gone could not be taken up again.
	fmt.Println("\n# Old keys and quotas")
	for _, e := range edits {
		if err := t.do(fmt.Sprintf("update %s: remove %v", ref(e.o), keys(e.meta)), func() error {
			err := t.patch(ctx, e.gvr, e.o, map[string]any{"metadata": e.meta})
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}); err != nil {
			return err
		}
	}
	qs, err := t.list(ctx, quotas)
	if err != nil {
		return err
	}
	for i := range qs {
		if n := qs[i].GetName(); slices.Contains(oldQuotas, n) {
			if err := t.do("delete "+ref(&qs[i]), func() error {
				return t.dyn.Resource(quotas).Namespace(qs[i].GetNamespace()).Delete(ctx, n, metav1.DeleteOptions{})
			}); err != nil {
				return err
			}
		}
	}
	fmt.Println("\n# Old objects")
	for _, k := range t.kinds {
		for i := range t.old[k.name] {
			if err := t.drop(ctx, k.old, &t.old[k.name][i]); err != nil {
				return err
			}
		}
	}
	for _, k := range t.kinds {
		name := k.old.Resource + "." + k.old.Group
		if err := t.do("delete CRD "+name, func() error {
			// Never with objects left: they would go by cascade.
			if left, err := t.list(ctx, k.old); err != nil {
				return err
			} else if len(left) > 0 {
				return fmt.Errorf("%d object(s) left", len(left))
			}
			return t.dyn.Resource(crds).Delete(ctx, name, metav1.DeleteOptions{})
		}); err != nil {
			return err
		}
	}
	if err := t.markCleaning(ctx, nil); err != nil {
		return err
	}
	if err := t.leftovers(ctx); err != nil {
		return err
	}
	fmt.Print(`
Left to you, once nothing needs them:
  kubectl get clusterrole,clusterrolebinding,priorityclass -o name | grep /frame-
  kubectl get role,rolebinding -A | grep frame-
  kubectl -n kube-system delete daemonset frame-node-tuning-agent frame-node-updates --ignore-not-found
  kubectl -n cluster-control get secret,certificate,issuer -o name | grep /frame-
  kubectl delete namespace frame-system   # with everything listed above
`)
	return nil
}
