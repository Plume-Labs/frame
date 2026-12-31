package release

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/hearthrack/hearthrack/internal/updater"
	"github.com/hearthrack/hearthrack/test/manifests"
)

// renderBundle writes a release.json and renders hack/release-bundle.sh from it.
//
// go test caches a passing result against the files the test opened; kustomize
// reads config/ and deploy/ in another process, invisible to it. So they are
// read here too, and editing a manifest re-runs this test.
func renderBundle(t *testing.T) (updater.Manifest, []byte) {
	t.Helper()
	root := manifests.Root(t)
	for _, dir := range []string{"config", "deploy/kubernetes", "hack/release-bundle.sh"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				_, _ = os.ReadFile(p)
			}
			return nil
		})
	}
	raw := runManifest(t, append(digestEnv("c"), "PUBLISHED_AT=2026-01-02T03:04:05Z"), "1.2.0", "stable", "acme")
	m, err := updater.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "release.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(root, "hack", "release-bundle.sh"), path)
	if os.Getenv("KUSTOMIZE") == "" {
		cmd.Env = append(os.Environ(), "KUSTOMIZE="+filepath.Join(root, "bin", "kustomize"))
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("release-bundle.sh: %v: %s — run `make kustomize`", err, stderr.String())
	}
	return m, out
}

// workloads decodes the Deployments and DaemonSets of a multi-document YAML.
func workloads(t *testing.T, bundle []byte) []client.Object {
	t.Helper()
	var objs []client.Object
	dec := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(bundle), 4096)
	for {
		var u unstructured.Unstructured
		if err := dec.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		var obj client.Object
		switch u.GetKind() {
		case "Deployment":
			obj = &appsv1.Deployment{}
		case "DaemonSet":
			obj = &appsv1.DaemonSet{}
		default:
			continue
		}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, obj); err != nil {
			t.Fatal(err)
		}
		objs = append(objs, obj)
	}
	return objs
}

// A fresh install from the release's bundle is that release, as the updater
// sees it: every component it patches is in the bundle, on the exact reference
// release.json names, so DetectCurrent names the version instead of refusing
// with UnknownCurrentVersion. The updater and release-sync come with it, on the
// updater image of the same release.
func TestBundleIsDetectedAsItsRelease(t *testing.T) {
	m, bundle := renderBundle(t)
	objs := workloads(t, bundle)
	s := runtime.NewScheme()
	_ = appsv1.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
	k := &updater.KubeCluster{Client: c, Workloads: updater.DefaultWorkloads()}
	running, err := k.Running(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range running {
		seen[r.Component] = true
		if r.Image != m.Images[r.Component] {
			t.Errorf("%s runs %q, release.json names %q", r.Component, r.Image, m.Images[r.Component])
		}
	}
	for _, comp := range updater.Components {
		if !seen[comp] {
			t.Errorf("component %s: its workload %+v is not in the bundle", comp, updater.DefaultWorkloads()[comp])
		}
	}

	rel := updater.ReleaseFromManifest(m)
	if v := updater.DetectCurrent(running, map[string]updater.Release{m.Version: rel}); v != m.Version {
		t.Fatalf("DetectCurrent = %q, want %s", v, m.Version)
	}
	// Discriminating: a release differing by one digest is not this install.
	other := updater.Release{Version: "1.1.0", Images: maps.Clone(rel.Images)}
	other.Images["ui"] = strings.Replace(other.Images["ui"], "@sha256:c", "@sha256:d", 1)
	if v := updater.DetectCurrent(running, map[string]updater.Release{"1.1.0": other}); v != "" {
		t.Fatalf("a release with another console image was detected: %q", v)
	}

	for _, name := range []string{"hearthrack-updater", "hearthrack-release-sync"} {
		found := false
		for _, o := range objs {
			if d, ok := o.(*appsv1.Deployment); ok && d.Name == name && d.Namespace == "hearthrack-system" {
				found = true
				for _, ctr := range d.Spec.Template.Spec.Containers {
					if ctr.Image != m.Images[updater.UpdaterComponent] {
						t.Errorf("%s/%s runs %q, want the release's updater image", name, ctr.Name, ctr.Image)
					}
				}
			}
		}
		if !found {
			t.Errorf("Deployment hearthrack-system/%s is not in the bundle", name)
		}
	}
}

// containerImages returns every image of a containers or initContainers list
// anywhere in the bundle, whatever the kind (a CRD schema's "containers" is a
// map, not a list, and is skipped).
func containerImages(t *testing.T, bundle []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	var walk func(where string, v any)
	walk = func(where string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if list, ok := val.([]any); ok && (k == "containers" || k == "initContainers") {
					for _, c := range list {
						if cm, ok := c.(map[string]any); ok {
							img, _ := cm["image"].(string)
							name, _ := cm["name"].(string)
							out[where+"/"+name] = img
						}
					}
					continue
				}
				walk(where, val)
			}
		case []any:
			for _, e := range x {
				walk(where, e)
			}
		}
	}
	dec := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(bundle), 4096)
	for {
		var u unstructured.Unstructured
		if err := dec.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		walk(u.GetKind()+" "+u.GetNamespace()+"/"+u.GetName(), u.Object)
	}
	return out
}

// The bundle installs exactly what the release says: every container image is
// pinned by digest, third-party ones included (a tag can be moved under a
// signed release), and no kustomize placeholder is left for the cluster to
// reject or, worse, accept.
func TestBundleIsFullyPinnedAndHasNoPlaceholder(t *testing.T) {
	_, bundle := renderBundle(t)
	imgs := containerImages(t, bundle)
	if len(imgs) == 0 {
		t.Fatal("no container found in the bundle")
	}
	for where, img := range imgs {
		if !regexp.MustCompile(`@sha256:[0-9a-f]{64}$`).MatchString(img) {
			t.Errorf("%s: image %q is not pinned by digest", where, img)
		}
	}
	for _, placeholder := range []string{"SERVICE_NAME", "SERVICE_NAMESPACE"} {
		if bytes.Contains(bundle, []byte(placeholder)) {
			t.Errorf("the bundle still holds the kustomize placeholder %s", placeholder)
		}
	}
}
