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

package nodeupdates

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

const imageStatusFixture = "testdata/image-status"

// kernel is the clean tree's installed kernel, booted an hour ago.
var kernel = Kernel{Release: "6.8.0-51-generic", Boot: time.Now().Add(-time.Hour)}

// replayMixed answers a simulation with a captured `apt-get -s dist-upgrade` output
// (testdata/simulate-*.txt were produced by AptGet's command line in an
// ubuntu:24.04 container: read-only tree, no network, uid 65534).
func replayMixed(context.Context, string) ([]byte, error) {
	return os.ReadFile("testdata/simulate-mixed.txt")
}

// copyTree copies a fixture tree so a test can change it; mtimes are set by the test.
func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func names(ps []Package) string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return strings.Join(out, ",")
}

func TestMixedTree(t *testing.T) {
	r := Collect(context.Background(), "testdata/trees/mixed", imageStatusFixture, kernel,
		[]string{"libfoo1", "notinstalled"}, replayMixed)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	// The held package waits but is reported as held; the new kernel package is
	// not an upgrade, its metapackage is; the phased one is included.
	if got := names(r.Pending); got != "bar,libfoo1,linux-generic,phasedpkg" {
		t.Errorf("pending = %s", got)
	}
	for _, p := range r.Pending {
		if p.Security != (p.Name == "libfoo1") {
			t.Errorf("%s: security = %v", p.Name, p.Security)
		}
		if p.Installed == "" || p.Candidate == "" || p.Installed == p.Candidate {
			t.Errorf("%s: installed %q candidate %q", p.Name, p.Installed, p.Candidate)
		}
	}
	if strings.Join(r.Held, ",") != "heldpkg" {
		t.Errorf("held = %v", r.Held)
	}
	if len(r.Installed) != 1 || r.Installed["libfoo1"] != "1.0-1" {
		t.Errorf("a watched package not installed must have no version: %v", r.Installed)
	}
}

func TestCleanTree(t *testing.T) {
	r := Collect(context.Background(), "testdata/trees/clean", imageStatusFixture, kernel, nil,
		func(context.Context, string) ([]byte, error) {
			return []byte("Calculating upgrade...\n0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n"), nil
		})
	if r.Err != nil || len(r.Pending) != 0 || len(r.Held) != 0 {
		t.Fatalf("err %v pending %v held %v", r.Err, r.Pending, r.Held)
	}
	if r.Reboot == nil || *r.Reboot {
		t.Errorf("the running kernel is the newest and nothing changed since boot: %v", r.Reboot)
	}
}

func TestRealUbuntuOutput(t *testing.T) {
	out, err := os.ReadFile("testdata/simulate-ubuntu-24.04.txt")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := parseSimulation(out, map[string]dpkgEntry{}, map[string]bool{"login": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) == 0 {
		t.Fatal("the capture has pending updates")
	}
	for _, p := range pending {
		if p.Name == "login" {
			t.Error("a held package is not pending")
		}
		if !p.Security || !validVersion(p.Installed) || !validVersion(p.Candidate) {
			t.Errorf("%+v", p)
		}
	}
}

func ageIndexes(t *testing.T, root, glob string, at time.Time) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(root, "var/lib/apt/lists", glob))
	if len(files) == 0 {
		t.Fatalf("no index matches %s", glob)
	}
	for _, f := range files {
		if err := os.Chtimes(f, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// A fresh -updates index must not hide a stale -security one (review of #298).
func TestStaleSecurityIndexIsNotFresh(t *testing.T) {
	root := copyTree(t, "testdata/trees/clean")
	ageIndexes(t, root, "*noble-security_Release", time.Now().Add(-30*24*time.Hour))
	ageIndexes(t, root, "*noble-updates_Release", time.Now())
	r := Collect(context.Background(), root, imageStatusFixture, kernel, nil, replayMixed)
	if age := time.Since(r.ListsTime); age < 7*24*time.Hour {
		t.Errorf("security index is 30 days old but lists age is %v", age.Round(time.Second))
	}
}

func TestFreshSecurityIndexIsFreshWhateverTheOthers(t *testing.T) {
	root := copyTree(t, "testdata/trees/clean")
	ageIndexes(t, root, "*noble-updates_Release", time.Now().Add(-30*24*time.Hour))
	ageIndexes(t, root, "*noble-security_Release", time.Now().Add(-time.Hour))
	if age := time.Since(securityListsTime(root)); age > 2*time.Hour {
		t.Errorf("age %v", age)
	}
}

func TestSecurityAgeUnknown(t *testing.T) {
	cases := map[string]string{
		"no security suite":      "Types: deb\nURIs: http://fixture.invalid/ubuntu\nSuites: noble-updates\nComponents: main\n",
		"security never fetched": "deb [trusted=yes arch=amd64] http://other.invalid/ubuntu jammy-security main\n",
	}
	for name, sources := range cases {
		t.Run(name, func(t *testing.T) {
			root := copyTree(t, "testdata/trees/clean")
			file := filepath.Join(root, "etc/apt/sources.list.d/fixture.sources")
			if strings.HasPrefix(sources, "deb ") {
				file = filepath.Join(root, "etc/apt/sources.list.d/extra.list")
			}
			_ = os.WriteFile(file, []byte(sources), 0o644)
			if got := securityListsTime(root); !got.IsZero() {
				t.Errorf("age known: %v", got)
			}
		})
	}
	// A disabled deb822 stanza is not a source.
	root := copyTree(t, "testdata/trees/clean")
	_ = os.WriteFile(filepath.Join(root, "etc/apt/sources.list.d/off.sources"),
		[]byte("Types: deb\nURIs: http://x.invalid/\nSuites: jammy-security\nComponents: main\nEnabled: no\n"), 0o644)
	if securityListsTime(root).IsZero() {
		t.Error("a disabled suite made the age unknown")
	}
}

func TestFailuresAreNeverUpToDate(t *testing.T) {
	ok := replayMixed
	status := func(version string) string {
		p := filepath.Join(t.TempDir(), "status")
		_ = os.WriteFile(p, []byte("Package: base-files\nStatus: install ok installed\nVersion: "+version+"\n\n"), 0o644)
		return p
	}
	cases := map[string]struct {
		prepare func(root string)
		sim     Simulator
		image   string
	}{
		"unreadable status": {prepare: func(root string) {
			_ = os.Chmod(filepath.Join(root, "var/lib/dpkg/status"), 0)
		}},
		"no lists": {prepare: func(root string) {
			_ = os.RemoveAll(filepath.Join(root, "var/lib/apt/lists"))
		}},
		"no sources": {prepare: func(root string) {
			_ = os.RemoveAll(filepath.Join(root, "etc/apt"))
		}},
		"apt fails":    {sim: func(context.Context, string) ([]byte, error) { return nil, errors.New("exit 100") }},
		"unknown line": {sim: func(context.Context, string) ([]byte, error) { return []byte("Inst something odd\n"), nil }},
		"label injection": {sim: func(context.Context, string) ([]byte, error) {
			return []byte("Inst bar [2.0-1] (2.1\"} 1 (x [all])\n"), nil
		}},
		"another release":    {image: status("12ubuntu4.7")},
		"dotted, same major": {image: status("13.1ubuntu1")},
		"kept back unknown": {sim: func(context.Context, string) ([]byte, error) {
			return []byte("The following packages have been kept back:\n  ghost\n"), nil
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "unreadable status" && os.Geteuid() == 0 {
				t.Skip("root reads a mode-0 file")
			}
			root := copyTree(t, "testdata/trees/mixed")
			if c.prepare != nil {
				c.prepare(root)
			}
			sim, img := ok, imageStatusFixture
			if c.sim != nil {
				sim = c.sim
			}
			if c.image != "" {
				img = c.image
			}
			r := Collect(context.Background(), root, img, kernel, []string{"libfoo1"}, sim)
			if r.Err == nil {
				t.Fatal("the reading succeeded")
			}
			m := gather(t, r)
			if v, ok := m["hearthrack_node_updates_read_success"]; !ok || v != 0 || m["hearthrack_node_update_pending"] != 0 ||
				m["hearthrack_node_update_held"] != 0 || m["hearthrack_node_package_installed"] != 0 || m["hearthrack_node_package_watched"] != 0 {
				t.Errorf("a failed reading published %v", m)
			}
		})
	}
}

func TestSeriesFollowTheLastReading(t *testing.T) {
	e := &Exporter{Node: "node-a", Now: time.Now}
	reg := prometheus.NewRegistry()
	reg.MustRegister(e)
	if fams, _ := reg.Gather(); len(fams) != 0 {
		t.Error("nothing read yet must publish nothing")
	}
	e.Set(Report{Pending: []Package{{Name: "a", Installed: "1", Candidate: "2"}, {Name: "b", Installed: "1", Candidate: "2"}}, ListsTime: time.Now()})
	e.Set(Report{Pending: []Package{{Name: "b", Installed: "1", Candidate: "2", Security: true}}, ListsTime: time.Now()})
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() == "hearthrack_node_update_pending" && len(f.GetMetric()) != 1 {
			t.Errorf("an upgraded package left a series: %v", f.GetMetric())
		}
		for _, m := range f.GetMetric() {
			if label(m, "node") != "node-a" {
				t.Errorf("%s has no node label", f.GetName())
			}
		}
	}
}

func TestReadWatched(t *testing.T) {
	p := filepath.Join(t.TempDir(), "watched")
	_ = os.WriteFile(p, []byte("# comment\nopenssl\n\nopenssl\nlibc6:amd64\nBad Name\nx\"}\n"), 0o644)
	got, bad, err := ReadWatched(p)
	if err != nil || strings.Join(got, ",") != "openssl,libc6:amd64" || len(bad) != 2 {
		t.Errorf("got %v bad %v err %v", got, bad, err)
	}
	if got, _, err := ReadWatched(filepath.Join(t.TempDir(), "absent")); err != nil || got != nil {
		t.Errorf("an absent list is empty: %v %v", got, err)
	}
}

// TestRealApt runs the real apt-get on the fixture trees. It only runs where the
// image's apt is: hack/node-updates-apt-check.sh builds this test and runs it in
// an ubuntu:24.04 container with the DaemonSet's constraints.
func TestRealApt(t *testing.T) {
	if os.Getenv("NODE_UPDATES_REAL_APT") != "1" {
		t.Skip("set NODE_UPDATES_REAL_APT=1 inside an ubuntu:24.04 container")
	}
	if runtime.GOARCH != "amd64" {
		t.Skip("the fixture indexes are binary-amd64")
	}
	if _, err := exec.LookPath("/usr/bin/apt-get"); err != nil {
		t.Fatal(err)
	}
	r := Collect(context.Background(), "testdata/trees/mixed", "/var/lib/dpkg/status", kernel, []string{"libfoo1"}, AptGet)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if got := names(r.Pending); got != "bar,libfoo1,linux-generic,phasedpkg" {
		t.Errorf("pending = %s", got)
	}
	if strings.Join(r.Held, ",") != "heldpkg" {
		t.Errorf("held = %v", r.Held)
	}
	r = Collect(context.Background(), "testdata/trees/clean", "/var/lib/dpkg/status", kernel, nil, AptGet)
	if r.Err != nil || len(r.Pending) != 0 {
		t.Errorf("clean: err %v pending %v", r.Err, r.Pending)
	}
}

// A watched package that is not installed is told apart from one nobody watches.
func TestWatchedNamesArePublishedOnce(t *testing.T) {
	m := gather(t, Report{Watched: []string{"openssl", "absent", "openssl"}, Installed: map[string]string{"openssl": "3.0"}})
	if m["hearthrack_node_package_watched"] != 2 || m["hearthrack_node_package_installed"] != 1 {
		t.Errorf("got %v", m)
	}
}

func gather(t *testing.T, r Report) map[string]float64 {
	t.Helper()
	e := &Exporter{Node: "n", Now: time.Now}
	e.Set(r)
	reg := prometheus.NewRegistry()
	reg.MustRegister(e)
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, f := range fams {
		if f.GetName() == "hearthrack_node_updates_read_success" {
			out[f.GetName()] = f.GetMetric()[0].GetGauge().GetValue()
			continue
		}
		out[f.GetName()] = float64(len(f.GetMetric()))
	}
	return out
}

func label(m *dto.Metric, name string) string {
	for _, l := range m.GetLabel() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}
