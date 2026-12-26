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

// Package nodeupdates reads what waits to be updated on a node, from the
// node's dpkg and apt state mounted read-only, and never changes anything
// (docs/specs/2026-12-26-mises-a-jour-des-noeuds.md).
package nodeupdates

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Package is one installed package that has a newer candidate.
type Package struct {
	Name      string
	Installed string
	// Candidate is empty for a package apt keeps back: it waits, its version is not in the simulation.
	Candidate string
	Security  bool
}

// Report is one reading of a node. Pending, Held and Installed are only
// meaningful when Err is nil; Reboot and ListsTime are read independently.
type Report struct {
	Err       error
	Pending   []Package
	Held      []string
	Installed map[string]string
	// Reboot is nil when it could not be determined (see rebootRequired).
	Reboot *bool
	// Watched are the watched names this reading looked up, installed or not.
	Watched []string
	// ListsTime is the publication of the oldest security index; zero when
	// unknown, or when an enabled security suite has no index.
	ListsTime time.Time
}

// Simulator runs apt's simulation against the tree at root and returns its standard output.
type Simulator func(ctx context.Context, root string) ([]byte, error)

// Collect reads the tree at root (the host's /, mounted read-only). imageStatus
// is the dpkg status of the image that runs apt, to refuse a host apt does not
// match. k is the running kernel, read from the container's /proc, which is the host's.
func Collect(ctx context.Context, root, imageStatus string, k Kernel, watched []string, simulate Simulator) Report {
	r := Report{Reboot: rebootRequired(root, k), ListsTime: securityListsTime(root)}
	r.Err = r.readPackages(ctx, root, imageStatus, watched, simulate)
	return r
}

func (r *Report) readPackages(ctx context.Context, root, imageStatus string, watched []string, simulate Simulator) error {
	if !hasIndex(root) {
		// Without indexes apt sees no candidate and every node would look up to date.
		return errors.New("no apt index found")
	}
	if !hasSources(root) {
		return errors.New("no apt source found under etc/apt") // same: an empty answer, not an up-to-date node
	}
	host, err := readStatus(filepath.Join(root, "var/lib/dpkg/status"))
	if err != nil {
		return err
	}
	img, err := readStatus(imageStatus)
	if err != nil {
		return fmt.Errorf("image dpkg status: %w", err)
	}
	if h, i := release(host["base-files"].version), release(img["base-files"].version); h == "" || h != i {
		return fmt.Errorf("host release %q is not the image's %q: apt would not read its state the same way", h, i)
	}
	out, err := simulate(ctx, root)
	if err != nil {
		return err
	}
	for name, p := range host {
		if p.hold {
			r.Held = append(r.Held, name)
		}
	}
	sort.Strings(r.Held)
	held := map[string]bool{}
	for _, n := range r.Held {
		held[n] = true
	}
	if r.Pending, err = parseSimulation(out, host, held); err != nil {
		return err
	}
	r.Installed = map[string]string{}
	r.Watched = watched
	for _, n := range watched {
		if p, ok := host[n]; ok && p.installed {
			r.Installed[n] = p.version
		}
	}
	for n, v := range r.Installed {
		if !validVersion(v) {
			return fmt.Errorf("installed version of %s is not a version: %q", n, v)
		}
	}
	for _, n := range r.Held {
		if !validName(n) {
			return fmt.Errorf("held package name is not a package name: %q", n)
		}
	}
	return nil
}

func hasIndex(root string) bool {
	m, _ := filepath.Glob(filepath.Join(root, "var/lib/apt/lists/*Release"))
	return len(m) > 0
}

// securityListsTime is the publication of the oldest security index the node
// holds: apt stamps an index with the archive's modification time, and the
// security suites are republished often, so an old one means the node stopped
// refreshing them. A security suite the sources enable but no index for, or no
// security suite at all, gives zero: unknown, never fresh.
func securityListsTime(root string) time.Time {
	suites := securitySuites(root)
	if len(suites) == 0 {
		return time.Time{}
	}
	lists := filepath.Join(root, "var/lib/apt/lists")
	entries, err := os.ReadDir(lists)
	if err != nil {
		return time.Time{}
	}
	var oldest time.Time
	for suite := range suites {
		// The newer of InRelease and Release, per archive serving this suite.
		perIndex := map[string]time.Time{}
		for _, e := range entries {
			n := e.Name()
			base, ok := strings.CutSuffix(n, "_InRelease")
			if !ok {
				base, ok = strings.CutSuffix(n, "_Release")
			}
			if !ok || !strings.HasSuffix(base, "_dists_"+strings.ReplaceAll(suite, "/", "_")) {
				continue
			}
			st, err := os.Stat(filepath.Join(lists, n))
			if err != nil {
				return time.Time{}
			}
			if st.ModTime().After(perIndex[base]) {
				perIndex[base] = st.ModTime()
			}
		}
		if len(perIndex) == 0 {
			return time.Time{} // enabled and never fetched
		}
		for _, t := range perIndex {
			if oldest.IsZero() || t.Before(oldest) {
				oldest = t
			}
		}
	}
	return oldest
}

// securitySuites are the enabled binary suites named *-security, from
// sources.list, sources.list.d/*.list (one-line) and sources.list.d/*.sources (deb822).
func securitySuites(root string) map[string]bool {
	out := map[string]bool{}
	add := func(suite string) {
		if strings.HasSuffix(suite, "-security") {
			out[suite] = true
		}
	}
	oneLine := []string{filepath.Join(root, "etc/apt/sources.list")}
	more, _ := filepath.Glob(filepath.Join(root, "etc/apt/sources.list.d/*.list"))
	for _, p := range append(oneLine, more...) {
		raw, _ := os.ReadFile(p)
		for line := range strings.SplitSeq(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) < 3 || f[0] != "deb" {
				continue
			}
			f = f[1:]
			if strings.HasPrefix(f[0], "[") { // [options] may hold spaces
				for len(f) > 0 && !strings.HasSuffix(f[0], "]") {
					f = f[1:]
				}
				if len(f) > 0 {
					f = f[1:]
				}
			}
			if len(f) >= 2 {
				add(f[1])
			}
		}
	}
	deb822, _ := filepath.Glob(filepath.Join(root, "etc/apt/sources.list.d/*.sources"))
	for _, p := range deb822 {
		raw, _ := os.ReadFile(p)
		for stanza := range strings.SplitSeq(string(raw), "\n\n") {
			fields := map[string]string{}
			for line := range strings.SplitSeq(stanza, "\n") {
				if k, v, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, "#") {
					fields[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
				}
			}
			if !slices.Contains(strings.Fields(fields["types"]), "deb") || strings.EqualFold(fields["enabled"], "no") {
				continue
			}
			for suite := range strings.FieldsSeq(fields["suites"]) {
				add(suite)
			}
		}
	}
	return out
}

func hasSources(root string) bool {
	if st, err := os.Stat(filepath.Join(root, "etc/apt/sources.list")); err == nil && st.Size() > 0 {
		return true
	}
	for _, ext := range []string{"*.list", "*.sources"} {
		if m, _ := filepath.Glob(filepath.Join(root, "etc/apt/sources.list.d", ext)); len(m) > 0 {
			return true
		}
	}
	return false
}

type dpkgEntry struct {
	version   string
	installed bool
	hold      bool
}

// readStatus parses a dpkg status file, keyed by package name.
func readStatus(path string) (map[string]dpkgEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]dpkgEntry{}
	var name string
	var e dpkgEntry
	flush := func() {
		if name != "" {
			out[name] = e
		}
		name, e = "", dpkgEntry{}
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "Package: "):
			name = strings.TrimSpace(strings.TrimPrefix(line, "Package: "))
		case strings.HasPrefix(line, "Version: "):
			e.version = strings.TrimSpace(strings.TrimPrefix(line, "Version: "))
		case strings.HasPrefix(line, "Status: "):
			f := strings.Fields(strings.TrimPrefix(line, "Status: "))
			e.hold = len(f) == 3 && f[0] == "hold"
			e.installed = len(f) == 3 && f[2] == "installed"
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	flush()
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no package", path)
	}
	return out, nil
}

// release is what a base-files version says of the distribution: "13ubuntu" for
// Ubuntu 24.04 (13ubuntu10.5), "12ubuntu" for 22.04, "13debian" for Debian 13
// (13.8). Only the character right after the leading digits decides, so a
// dotted version never passes for an Ubuntu one.
func release(v string) string {
	i := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' })
	switch {
	case i <= 0:
		return ""
	case strings.HasPrefix(v[i:], "ubuntu"):
		return v[:i] + "ubuntu"
	default:
		return v[:i] + "debian"
	}
}

var (
	instUpgrade = regexp.MustCompile(`^Inst (\S+) \[([^\]]+)\] \((\S+) ([^\[]*)\[[^\]]*\]\)`)
	instNew     = regexp.MustCompile(`^Inst (\S+) \((\S+) `)
	// Debian policy names, with dpkg's :arch qualifier on a foreign architecture.
	nameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*(:[a-z0-9-]+)?$`)
	versionRe = regexp.MustCompile(`^[A-Za-z0-9.+~:-]+$`)
)

func validName(s string) bool    { return len(s) <= 128 && nameRe.MatchString(s) }
func validVersion(s string) bool { return len(s) <= 128 && versionRe.MatchString(s) }

// parseSimulation reads `apt-get -s dist-upgrade` in the C locale. A line it
// does not understand fails the whole reading: a package left out would make
// the node look more up to date than it is.
func parseSimulation(out []byte, host map[string]dpkgEntry, held map[string]bool) ([]Package, error) {
	var pending []Package
	keptBack := false
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if keptBack {
			if strings.HasPrefix(line, " ") {
				for n := range strings.FieldsSeq(line) {
					if held[n] {
						continue
					}
					if !validName(n) || !validVersion(host[n].version) {
						return nil, fmt.Errorf("kept-back package is not readable: %q", n)
					}
					pending = append(pending, Package{Name: n, Installed: host[n].version})
				}
				continue
			}
			keptBack = false
		}
		switch {
		case line == "The following packages have been kept back:":
			keptBack = true
		case strings.HasPrefix(line, "Inst "):
			if m := instUpgrade.FindStringSubmatch(line); m != nil {
				if !validName(m[1]) || !validVersion(m[2]) || !validVersion(m[3]) {
					return nil, fmt.Errorf("simulation line is not a package: %q", line)
				}
				if m[2] == m[3] {
					continue // same version rebuilt elsewhere: a reinstall, not an update
				}
				pending = append(pending, Package{Name: m[1], Installed: m[2], Candidate: m[3], Security: fromSecurity(m[4])})
				continue
			}
			if instNew.MatchString(line) {
				continue // a new dependency (a new kernel): its upgraded parent is what waits
			}
			return nil, fmt.Errorf("simulation line not understood: %q", line)
		}
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].Name < pending[j].Name })
	return pending, sc.Err()
}

// fromSecurity reads "Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security ".
func fromSecurity(origins string) bool {
	for o := range strings.SplitSeq(origins, ",") {
		o = strings.TrimSpace(o)
		if strings.HasSuffix(o[strings.LastIndex(o, "/")+1:], "-security") {
			return true
		}
	}
	return false
}

// AptGet is the one command this package runs. Every argument is fixed but the
// root, which the binary sets to a constant.
//
//   - -s: simulate; with Debug::NoLocking it opens no lock on the read-only tree.
//   - Dir::Cache is a scratch directory and both binary caches are disabled, so
//     apt builds its cache in memory and writes nothing.
//   - Phased updates are all included, so the answer does not depend on the
//     machine-id the container does not share with the host; it then agrees with
//     `apt list --upgradable`.
//   - dist-upgrade, not upgrade, so an upgrade that needs a new package (a new
//     kernel ABI) is not kept back.
func AptGet(ctx context.Context, root string) ([]byte, error) {
	// apt reads a relative Dir:: option under "/", not under the working directory.
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/apt-get", "-s",
		"-o", "Debug::NoLocking=true",
		"-o", "Dir::State="+filepath.Join(root, "var/lib/apt"),
		"-o", "Dir::State::status="+filepath.Join(root, "var/lib/dpkg/status"),
		"-o", "Dir::Etc="+filepath.Join(root, "etc/apt"),
		"-o", "Dir::Cache=/tmp/apt",
		"-o", "Dir::Cache::pkgcache=",
		"-o", "Dir::Cache::srcpkgcache=",
		"-o", "Dir::Log=/tmp/apt",
		"-o", "APT::Get::Always-Include-Phased-Updates=true",
		"dist-upgrade")
	// A fixed environment: the C locale for the parser, and no APT_CONFIG.
	cmd.Env = []string{"LC_ALL=C", "LANG=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/tmp"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := stderr.String()
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		return nil, fmt.Errorf("apt-get: %w: %s", err, strings.TrimSpace(msg))
	}
	return out, nil
}

// ReadWatched reads the watched list: one package name per line, # comments.
// A name that is not a package name is left out and returned in bad.
func ReadWatched(path string) (names, bad []string, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || seen[line] {
			continue
		}
		seen[line] = true
		if validName(line) && len(names) < maxWatched {
			names = append(names, line)
		} else {
			bad = append(bad, line)
		}
	}
	return names, bad, nil
}

// maxWatched bounds the series one node publishes for the watched list.
const maxWatched = 1000
