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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Kernel is the running kernel. A container shares the host's kernel, so its
// /proc/sys/kernel/osrelease and the btime of /proc/stat are the node's.
type Kernel struct {
	Release string
	Boot    time.Time
}

// ReadKernel reads the running kernel from proc (normally "/proc").
func ReadKernel(proc string) (Kernel, error) {
	rel, err := os.ReadFile(filepath.Join(proc, "sys/kernel/osrelease"))
	if err != nil {
		return Kernel{}, err
	}
	stat, err := os.ReadFile(filepath.Join(proc, "stat"))
	if err != nil {
		return Kernel{}, err
	}
	for line := range strings.SplitSeq(string(stat), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			sec, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil || sec <= 0 {
				return Kernel{}, fmt.Errorf("btime %q", v)
			}
			return Kernel{Release: strings.TrimSpace(string(rel)), Boot: time.Unix(sec, 0)}, nil
		}
	}
	return Kernel{}, errors.New("no btime in stat")
}

// rebootPackages are those whose upgrade can make Ubuntu 24.04 write
// /run/reboot-required (their maintainer scripts, read in the 24.04 packages):
// libc6 and dbus on every upgrade; apparmor from before 4.0.1really4.0.1-0ubuntu0.24.04.7;
// libpam0g during a release upgrade with a display manager installed; podman
// from 4.9.3+ds1-1ubuntu0.1 or older with containers running. A kernel image does
// it through unattended-upgrades' kernel hook, and needrestart after a microcode
// update. Any upgrade of these since boot counts, without their conditions:
// this over-asks for apparmor, libpam0g and podman, which is the safe side.
var rebootPackages = map[string]bool{
	"libc6": true, "dbus": true, "apparmor": true, "libpam0g": true, "podman": true,
	"intel-microcode": true, "amd64-microcode": true,
}

// rebootRequired says whether the node needs a reboot, from what the DaemonSet
// already mounts (the host's /run is not mounted: a read-only mount still lets
// a pod connect to the sockets there). It is true when an installed kernel
// image is newer than the running one, or when a package of rebootPackages, or
// a kernel image, was installed or upgraded since boot (dpkg rewrites its
// info/<package>.list on every unpack). Nil when it cannot be determined.
func rebootRequired(root string, k Kernel) *bool {
	if k.Release == "" || k.Boot.IsZero() {
		return nil
	}
	status, err := readStatus(filepath.Join(root, "var/lib/dpkg/status"))
	if err != nil {
		return nil
	}
	yes, no := true, false
	for name, p := range status {
		if !p.installed {
			continue
		}
		image, isImage := strings.CutPrefix(name, "linux-image-")
		if isImage && newerKernel(image, k.Release) {
			return &yes
		}
		if !isImage && !rebootPackages[name] {
			continue
		}
		changed, err := changedSince(filepath.Join(root, "var/lib/dpkg/info"), name, k.Boot)
		if err != nil {
			return nil
		}
		if changed {
			return &yes
		}
	}
	return &no
}

// changedSince reports whether info/<name>.list or info/<name>:<arch>.list is newer than t.
func changedSince(info, name string, t time.Time) (bool, error) {
	paths, err := filepath.Glob(filepath.Join(info, name+":*.list"))
	if err != nil {
		return false, err
	}
	paths = append(paths, filepath.Join(info, name+".list"))
	for _, p := range paths {
		st, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if st.ModTime().After(t) {
			return true, nil
		}
	}
	return false, nil
}

// newerKernel compares two kernel releases of the same flavour, like
// "6.8.0-51-generic" and "6.8.0-50-generic", by their numbers. Another flavour
// or a name that is not a release (linux-image-generic) is never newer.
func newerKernel(candidate, running string) bool {
	cn, cf := kernelParts(candidate)
	rn, rf := kernelParts(running)
	if cn == nil || rn == nil || cf != rf {
		return false
	}
	for i := 0; i < len(cn) && i < len(rn); i++ {
		if cn[i] != rn[i] {
			return cn[i] > rn[i]
		}
	}
	return len(cn) > len(rn)
}

// kernelParts splits "6.8.0-51-generic" into [6 8 0 51] and "generic".
func kernelParts(rel string) ([]int, string) {
	var nums []int
	fields := strings.FieldsFunc(rel, func(r rune) bool { return r == '.' || r == '-' })
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil {
			if i == 0 {
				return nil, ""
			}
			return nums, strings.Join(fields[i:], "-")
		}
		nums = append(nums, n)
	}
	return nums, ""
}
