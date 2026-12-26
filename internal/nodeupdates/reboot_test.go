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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withLibc6 adds an installed libc6 to a copy of the clean tree, its file list
// written at listTime.
func withLibc6(t *testing.T, listTime time.Time) string {
	t.Helper()
	return withPackage(t, "libc6", "libc6:amd64.list", listTime)
}

// withPackage installs name in a copy of the clean tree (unless it already is)
// and writes info/<list> at listTime.
func withPackage(t *testing.T, name, list string, listTime time.Time) string {
	t.Helper()
	root := copyTree(t, "testdata/trees/clean")
	status := filepath.Join(root, "var/lib/dpkg/status")
	if raw, _ := os.ReadFile(status); !strings.Contains(string(raw), "Package: "+name+"\n") {
		f, err := os.OpenFile(status, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("Package: " + name + "\nStatus: install ok installed\nArchitecture: amd64\nVersion: 1.0-1\n\n")
		_ = f.Close()
	}
	list = filepath.Join(root, "var/lib/dpkg/info", list)
	_ = os.MkdirAll(filepath.Dir(list), 0o755)
	_ = os.WriteFile(list, []byte("/.\n"), 0o644)
	if err := os.Chtimes(list, listTime, listTime); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRebootRequired(t *testing.T) {
	boot := time.Now().Add(-time.Hour)
	cases := []struct {
		name string
		root string
		k    Kernel
		want *bool
	}{
		{"running the newest kernel, nothing changed", withLibc6(t, boot.Add(-time.Hour)), Kernel{"6.8.0-51-generic", boot}, new(false)},
		{"a newer kernel installed", "testdata/trees/clean", Kernel{"6.8.0-50-generic", boot}, new(true)},
		{"a newer kernel of another flavour", "testdata/trees/clean", Kernel{"6.8.0-50-lowlatency", boot}, new(false)},
		{"libc6 upgraded since boot", withLibc6(t, boot.Add(time.Minute)), Kernel{"6.8.0-51-generic", boot}, new(true)},
		{"apparmor upgraded since boot", withPackage(t, "apparmor", "apparmor.list", boot.Add(time.Minute)),
			Kernel{"6.8.0-51-generic", boot}, new(true)},
		{"apparmor upgraded before boot", withPackage(t, "apparmor", "apparmor.list", boot.Add(-time.Minute)),
			Kernel{"6.8.0-51-generic", boot}, new(false)},
		// The running kernel's own image reinstalled since boot: a kernel image is
		// checked even though it is not in rebootPackages.
		{"running kernel image rewritten since boot",
			withPackage(t, "linux-image-6.8.0-51-generic", "linux-image-6.8.0-51-generic.list", boot.Add(time.Minute)),
			Kernel{"6.8.0-51-generic", boot}, new(true)},
		{"running kernel unknown", "testdata/trees/clean", Kernel{"", boot}, nil},
		{"boot time unknown", "testdata/trees/clean", Kernel{"6.8.0-51-generic", time.Time{}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := rebootRequired(c.root, c.k)
			if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
				t.Errorf("got %v, want %v", show(got), show(c.want))
			}
		})
	}
}

func TestRebootUnknownWhenTheFileListsCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	root := withLibc6(t, time.Now())
	info := filepath.Join(root, "var/lib/dpkg/info")
	_ = os.Chmod(info, 0)
	t.Cleanup(func() { _ = os.Chmod(info, 0o755) })
	if got := rebootRequired(root, Kernel{"6.8.0-51-generic", time.Now().Add(-time.Hour)}); got != nil {
		t.Errorf("got %v, want unknown", *got)
	}
}

func TestReadKernel(t *testing.T) {
	proc := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proc, "sys/kernel"), 0o755)
	_ = os.WriteFile(filepath.Join(proc, "sys/kernel/osrelease"), []byte("6.8.0-51-generic\n"), 0o644)
	_ = os.WriteFile(filepath.Join(proc, "stat"), []byte("cpu  1 2 3\nbtime 1797445209\nprocesses 9\n"), 0o644)
	k, err := ReadKernel(proc)
	if err != nil || k.Release != "6.8.0-51-generic" || k.Boot.Unix() != 1797445209 {
		t.Errorf("%+v %v", k, err)
	}
	_ = os.WriteFile(filepath.Join(proc, "stat"), []byte("cpu  1 2 3\n"), 0o644)
	if _, err := ReadKernel(proc); err == nil {
		t.Error("no btime must be an error")
	}
}

func show(b *bool) string {
	if b == nil {
		return "unknown"
	}
	if *b {
		return "true"
	}
	return "false"
}
