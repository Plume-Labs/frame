// migrate-from-frame moves a cluster installed under the project's former name
// to the hearthrack.com API groups, without deleting a workload or a volume.
//
//	go run ./hack/migrate-from-frame -backup DIR move             # says what it would do
//	go run ./hack/migrate-from-frame -backup DIR -apply move      # copies, adds keys, moves owners
//	... install the new version, check it ...
//	go run ./hack/migrate-from-frame -backup DIR -apply rollback  # back to the old version
//	go run ./hack/migrate-from-frame -backup DIR -apply cleanup   # deletes the old objects: no way back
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
	pods            = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	namespaces      = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	quotas          = schema.GroupVersionResource{Version: "v1", Resource: "resourcequotas"}
	deployments     = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	daemonsets      = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}
	priorityClasses = schema.GroupVersionResource{Group: "scheduling.k8s.io", Version: "v1", Resource: "priorityclasses"}
	crds            = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	clusterBindings = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
	roles           = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}
	roleBindings    = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}
	mutating        = schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "mutatingwebhookconfigurations"}
	validating      = schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations"}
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
		{daemonsets, "kube-system", "frame-node-tuning-agent"}, {daemonsets, "kube-system", "frame-node-updates"},
		consoleAuth, consoleUI,
	}
	newWriters = []workload{
		{deployments, newNS, "hearthrack-controller-manager"}, {deployments, newNS, "hearthrack-provisiond"},
		{deployments, newNS, "hearthrack-updater"}, {deployments, newNS, "hearthrack-release-sync"},
		{daemonsets, "kube-system", "hearthrack-node-tuning-agent"}, {daemonsets, "kube-system", "hearthrack-node-updates"},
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
}

func main() {
	apply := flag.Bool("apply", false, "write; without it, only say what would be written")
	backup := flag.String("backup", "", "directory the old objects are saved to (required)")
	kubeconfig := flag.String("kubeconfig", "", "path to the kubeconfig (default: KUBECONFIG, then ~/.kube/config)")
	kubeContext := flag.String("context", "", "kubeconfig context")
	flag.Parse()
	steps := map[string]func(*tool, context.Context) error{"move": (*tool).move, "rollback": (*tool).rollback, "cleanup": (*tool).cleanup}
	step, ok := steps[flag.Arg(0)]
	if !ok || *backup == "" || flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: migrate-from-frame -backup DIR [-apply] move|rollback|cleanup")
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
		fmt.Println("would", what)
		return nil
	}
	fmt.Println("-", what)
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
	return out, nil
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
				if gv.Group == "rbac.authorization.k8s.io" && strings.HasPrefix(items[i].GetName(), "frame-") {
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
		if left == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is still running", left)
		}
	}
}

// running names one pod of ws that still exists.
func (t *tool) running(ctx context.Context, ws []workload) (string, error) {
	for _, w := range ws {
		o, err := t.get(ctx, w.gvr, w.ns, w.name)
		if err != nil {
			return "", err
		}
		if o == nil {
			continue
		}
		sel, _, _ := unstructured.NestedStringMap(o.Object, "spec", "selector", "matchLabels")
		l, err := t.dyn.Resource(pods).Namespace(w.ns).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: sel})})
		if err != nil {
			return "", err
		}
		if len(l.Items) > 0 {
			return ref(&l.Items[0]), nil
		}
	}
	return "", nil
}

func (t *tool) start(ctx context.Context, ws []workload) error {
	for _, w := range ws {
		o, err := t.get(ctx, w.gvr, w.ns, w.name)
		if err != nil {
			return err
		}
		if o == nil || w == consoleAuth || w == consoleUI {
			continue
		}
		body := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"nodeSelector": map[string]any{stoppedKey: nil}}}}}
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

// save writes objects to the backup directory, readable by its owner alone:
// accounts carry their password hash. An existing file is kept: a second run
// must not replace the state before the first.
func (t *tool) save(name string, items []unstructured.Unstructured) error {
	path := filepath.Join(t.backup, name+".json")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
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
		return os.Rename(tmp, path)
	})
}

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

// nolint:gocyclo // one step after another, in the order that loses nothing
func (t *tool) move(ctx context.Context) error {
	why, err := t.refusals(ctx)
	if err != nil {
		return err
	}
	if len(why) > 0 {
		fmt.Println("Not possible yet:\n -", strings.Join(why, "\n - "))
		if t.apply {
			return errors.New("nothing was written")
		}
	}
	if o, err := t.get(ctx, deployments, newNS, "hearthrack-controller-manager"); err != nil {
		return err
	} else if n, _, _ := unstructured.NestedInt64(mapOf(o), "spec", "replicas"); n > 0 {
		return errors.New("the new manager already runs: its copies are live, and a move would write over them")
	}

	fmt.Println("\n# Stop what writes")
	if err := t.stop(ctx, oldWriters); err != nil {
		return err
	}
	// What the writers stored last is what must be copied.
	t.kinds = nil
	if err := t.load(ctx); err != nil {
		return err
	}

	fmt.Println("\n# Save")
	for _, k := range t.kinds {
		if err := t.save(k.old.Resource+"."+k.old.Group, t.old[k.name]); err != nil {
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

	fmt.Println("\n# Copy")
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
	for _, step := range []func(context.Context) error{t.copySecrets, t.copyPriorityClasses, t.copyBindings} {
		if err := step(ctx); err != nil {
			return err
		}
	}

	fmt.Println("\n# Keys and owners")
	return t.every(ctx, func(gvr schema.GroupVersionResource, o *unstructured.Unstructured) error {
		if o.GetNamespace() == oldNS || o.GetNamespace() == newNS || (gvr == namespaces && o.GetName() == oldNS) {
			return nil
		}
		meta, what := map[string]any{}, []string{}
		if m := t.conv.twins(o.GetLabels()); len(m) > 0 {
			meta["labels"], what = m, append(what, fmt.Sprintf("labels %v", keys(m)))
		}
		if m := t.conv.twins(o.GetAnnotations()); len(m) > 0 {
			meta["annotations"], what = m, append(what, fmt.Sprintf("annotations %v", keys(m)))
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
		return t.do(fmt.Sprintf("update %s: %s", ref(o), strings.Join(what, ", ")), func() error {
			return t.patch(ctx, gvr, o, map[string]any{"metadata": meta})
		})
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
		fmt.Printf("skip %s: %s\n", ref(old), why)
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
			return nil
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
		return t.patch(ctx, k.new, have, map[string]any{"metadata": map[string]any{"annotations": map[string]any{markAnnotation: string(old.GetUID())}}})
	})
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
		c.SetAnnotations(t.conv.meta(s.GetAnnotations()))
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

// createOnce leaves an object that exists alone: a first run made it, or the
// new version's manifests did.
func (t *tool) createOnce(ctx context.Context, gvr schema.GroupVersionResource, o *unstructured.Unstructured, owners []any) error {
	have, err := t.get(ctx, gvr, o.GetNamespace(), o.GetName())
	if err != nil || have != nil {
		return err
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

// copyBindings gives the new manager what a site gave the old one, in every
// namespace but the operator's, whose own manifests bring theirs.
func (t *tool) copyBindings(ctx context.Context) error {
	convert := func(v any) any {
		var walk func(any) any
		walk = func(v any) any {
			switch v := v.(type) {
			case string:
				return newName(t.conv.str(v))
			case []any:
				out := make([]any, len(v))
				for i := range v {
					out[i] = walk(v[i])
				}
				return out
			case map[string]any:
				out := map[string]any{}
				for k, e := range v {
					out[k] = walk(e)
				}
				return out
			}
			return v
		}
		return walk(v)
	}
	wanted := map[string]bool{}
	for _, gvr := range []schema.GroupVersionResource{clusterBindings, roleBindings, roles} {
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
			old := slices.DeleteFunc(slices.Clone(subjects), func(s any) bool { return s.(map[string]any)["namespace"] != oldNS })
			if !strings.HasPrefix(o.GetName(), "frame-") {
				// A site's own binding keeps its name, so the new account joins the old one in it.
				var missing []any
				for _, s := range old {
					if c := convert(s); !slices.ContainsFunc(subjects, func(h any) bool { return reflect.DeepEqual(h, c) }) {
						missing = append(missing, c)
					}
				}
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
			if gvr == clusterBindings {
				continue // the new version's manifests bring theirs
			}
			c := &unstructured.Unstructured{Object: map[string]any{"apiVersion": o.GetAPIVersion(), "kind": o.GetKind()}}
			c.SetName(newName(o.GetName()))
			c.SetNamespace(o.GetNamespace())
			c.SetLabels(t.conv.meta(o.GetLabels()))
			if gvr == roleBindings {
				if len(old) == 0 {
					continue
				}
				c.Object["subjects"], c.Object["roleRef"] = convert(subjects), convert(o.Object["roleRef"])
				roleRef, _ := o.Object["roleRef"].(map[string]any)
				wanted[o.GetNamespace()+"/"+fmt.Sprint(roleRef["name"])] = roleRef["kind"] == "Role"
			} else {
				if !wanted[o.GetNamespace()+"/"+o.GetName()] {
					continue
				}
				// resourceNames are the site's Secrets: they keep their name.
				rules, _ := t.conv.value(o.Object["rules"]).([]any)
				c.Object["rules"] = rules
			}
			if err := t.createOnce(ctx, gvr, c, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *tool) rollback(ctx context.Context) error {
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

	fmt.Println("\n# Bring the old version back")
	for _, gvr := range []schema.GroupVersionResource{mutating, validating} {
		b, err := os.ReadFile(filepath.Join(t.backup, gvr.Resource+".json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		var l unstructured.UnstructuredList
		if err := json.Unmarshal(b, &l); err != nil {
			return err
		}
		for i := range l.Items {
			o := l.Items[i].DeepCopy()
			delete(o.Object, "metadata")
			o.SetName(l.Items[i].GetName())
			o.SetLabels(l.Items[i].GetLabels())
			o.SetAnnotations(l.Items[i].GetAnnotations())
			if err := t.createOnce(ctx, gvr, o, nil); err != nil {
				return err
			}
		}
	}
	if err := t.start(ctx, oldWriters); err != nil {
		return err
	}
	if err := t.do("rename "+t.backup+": another move needs a fresh one", func() error {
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
	for _, k := range t.kinds {
		for i := range t.old[k.name] {
			old := &t.old[k.name][i]
			if skipped[k.name] != "" {
				continue
			}
			c, err := t.get(ctx, k.new, newNamespace(old.GetNamespace()), old.GetName())
			if err != nil {
				return err
			}
			// A copy deleted since is a deletion somebody asked for; one never made is not.
			if c != nil && c.GetAnnotations()[markAnnotation] != string(old.GetUID()) {
				return fmt.Errorf("%s has no finished copy: run move again", ref(old))
			}
			if c == nil {
				fmt.Printf("note: the copy of %s is gone\n", ref(old))
			}
		}
	}

	// Everything still held by the old names, before the first deletion.
	var held []string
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
		if gvr.Group != "rbac.authorization.k8s.io" && !slices.Contains([]string{"jobs", "workflows", "podgroups"}, gvr.Resource) &&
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
	if len(held) > 0 {
		fmt.Println("Not possible yet:\n -", strings.Join(held, "\n - "))
		if t.apply {
			return errors.New("nothing was written")
		}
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
	fmt.Print(`
Left to you, once nothing needs them:
  kubectl get clusterrole,clusterrolebinding,priorityclass -o name | grep /frame-
  kubectl get role,rolebinding -A | grep frame-
  kubectl -n kube-system delete daemonset frame-node-tuning-agent frame-node-updates --ignore-not-found
  kubectl -n cluster-control get secret,certificate,issuer -o name | grep /frame-
  kubectl get all,pvc,secret,configmap -n frame-system   # then: kubectl delete namespace frame-system
`)
	return nil
}
