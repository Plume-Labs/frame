// Package release checks what a tagged release publishes, without publishing
// anything: the gates of the release jobs in .github/workflows/build.yml and
// the release.json that hack/release-manifest.sh writes, read back by the
// parser the updater and release-sync use.
package release

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/hearthrack/hearthrack/internal/updater"
	"github.com/hearthrack/hearthrack/test/manifests"
)

// Every job that publishes something a site may install waits for the images
// to be built, scanned and run on kind: a release the console offers in one
// click must not name an image whose scan failed.
func TestReleaseJobsWaitForScanAndIntegration(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(manifests.Root(t), ".github", "workflows", "build.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Needs []string `json:"needs"`
			If    string   `json:"if"`
		} `json:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"release-manifest", "chart", "release"} {
		j, ok := wf.Jobs[job]
		if !ok {
			t.Fatalf("no %s job", job)
		}
		if !strings.Contains(j.If, "refs/tags/v") {
			t.Errorf("%s runs on more than release tags: if=%q", job, j.If)
		}
		for _, gate := range []string{"build", "scan", "integration"} {
			if !slices.Contains(j.Needs, gate) {
				t.Errorf("%s does not wait for %s (needs %v)", job, gate, j.Needs)
			}
		}
		// `if` carries !cancelled(), so `needs` only orders the jobs: the lock
		// is the explicit result check. Every job a release job waits for must
		// also be required to have succeeded in its `if`.
		for _, need := range j.Needs {
			if want := "needs." + need + ".result == 'success'"; !strings.Contains(j.If, want) {
				t.Errorf("%s waits for %s but its if does not require %q: if=%q", job, need, want, j.If)
			}
		}
	}
	// The install bundle is pinned to the signed release.json.
	if !slices.Contains(wf.Jobs["release"].Needs, "release-manifest") {
		t.Error("release does not wait for release-manifest")
	}
}

// digestEnv sets DIGEST_<NAME> for every image a release may name, so the
// script never asks a registry.
func digestEnv(digit string) []string {
	env := os.Environ()
	for _, c := range append(slices.Clone(updater.Components), updater.UpdaterComponent) {
		v := "DIGEST_" + strings.ToUpper(strings.ReplaceAll(c, "-", "_"))
		env = append(env, v+"=sha256:"+strings.Repeat(digit, 64))
	}
	return env
}

// runManifest runs hack/release-manifest.sh from the repository root.
func runManifest(t *testing.T, env []string, args ...string) []byte {
	t.Helper()
	root := manifests.Root(t)
	cmd := exec.Command("bash", append([]string{filepath.Join(root, "hack", "release-manifest.sh")}, args...)...)
	cmd.Dir = root
	cmd.Env = append(env, "RELEASE_POLICY_FILE="+filepath.Join(t.TempDir(), "absent.json"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("release-manifest.sh: %v: %s", err, stderr.String())
	}
	return out
}

// The script and the parser are two ends of one contract: whatever the release
// job writes, release-sync must accept, and it must name every component the
// updater applies plus the updater itself.
func TestReleaseManifestIsWhatTheUpdaterParses(t *testing.T) {
	// Read so that go test re-runs this when the script changes.
	if _, err := os.ReadFile(filepath.Join(manifests.Root(t), "hack", "release-manifest.sh")); err != nil {
		t.Fatal(err)
	}
	out := runManifest(t, digestEnv("a"), "1.2.0", "stable", "acme")
	m, err := updater.ParseManifest(out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := append(slices.Clone(updater.Components), updater.UpdaterComponent)
	for _, c := range want {
		if !strings.HasPrefix(m.Images[c], "ghcr.io/acme/") {
			t.Errorf("component %s: %q is not under the owner given", c, m.Images[c])
		}
	}
	if len(m.Images) != len(want) {
		t.Errorf("images %v, want exactly %v", m.Images, want)
	}
	if _, err := time.Parse(time.RFC3339, m.PublishedAt); err != nil {
		t.Errorf("publishedAt %q: %v", m.PublishedAt, err)
	}
}

// A re-run of the release job must write the same release.json: publishedAt is
// the commit's date, not the clock's.
func TestReleaseManifestIsDeterministic(t *testing.T) {
	first := runManifest(t, digestEnv("b"), "1.2.0-beta.1", "beta", "acme")
	time.Sleep(1100 * time.Millisecond) // past a second boundary: a clock would show
	second := runManifest(t, digestEnv("b"), "1.2.0-beta.1", "beta", "acme")
	if string(first) != string(second) {
		t.Fatalf("two runs differ:\n%s\n%s", first, second)
	}
	m, err := updater.ParseManifest(first)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := exec.Command("git", "-C", manifests.Root(t), "log", "-1", "--format=%cI", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	want, err := time.Parse(time.RFC3339, strings.TrimSpace(string(commit)))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := time.Parse(time.RFC3339, m.PublishedAt)
	if !got.Equal(want) {
		t.Errorf("publishedAt %s, want the commit date %s", got, want)
	}

	env := append(digestEnv("b"), "PUBLISHED_AT=2026-01-02T03:04:05Z")
	m, _ = updater.ParseManifest(runManifest(t, env, "1.2.0-beta.1", "beta", "acme"))
	if m.PublishedAt != "2026-01-02T03:04:05Z" {
		t.Errorf("PUBLISHED_AT not honoured: %q", m.PublishedAt)
	}
}

// A Trivy DB download that fails fails the scan, and the scan gates every
// release: each Trivy step has more than one DB source to fall back to.
func TestTrivyStepsHaveDBFallbacks(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(manifests.Root(t), ".github", "workflows", "build.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Env  map[string]string `json:"env"`
		Jobs map[string]struct {
			Steps []struct {
				Name string            `json:"name"`
				Uses string            `json:"uses"`
				Env  map[string]string `json:"env"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	resolve := func(v string) string {
		if name, ok := strings.CutPrefix(v, "${{ env."); ok {
			return wf.Env[strings.TrimSuffix(name, " }}")]
		}
		return v
	}
	n := 0
	for job, j := range wf.Jobs {
		for _, st := range j.Steps {
			if !strings.HasPrefix(st.Uses, "aquasecurity/trivy-action@") {
				continue
			}
			n++
			for _, v := range []string{"TRIVY_DB_REPOSITORY", "TRIVY_JAVA_DB_REPOSITORY"} {
				if repos := strings.Split(resolve(st.Env[v]), ","); len(repos) < 2 || repos[0] == "" {
					t.Errorf("%s / %s: %s has no fallback: %q", job, st.Name, v, st.Env[v])
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no Trivy step found")
	}
}
