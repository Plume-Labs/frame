// Package rescue is the "Secours" entry of the Hearthrack ISO: the same live
// system as the installer, booted in RAM, with a small menu to read what the
// machine holds (R1, read only) and to repair or reinstall a broken node (R2).
//
// It never downloads code (everything is in the image), never writes to a disk
// without the person retyping that disk's serial, and journals every action
// without a secret. Like internal/installer it imports nothing from Kubernetes.
package rescue

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Plume-Labs/frame/internal/installer"
)

// Runner executes a command; a test swaps it for a recorder.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Journal appends one JSON line per action: when, who, what, on which disk and
// how it ended. It has no field a secret could go in: the operator's name, the
// action's name, a by-id path and a result word.
type Journal struct {
	Path string
	Now  func() time.Time
	mu   sync.Mutex
}

// Entry is one journal line.
type Entry struct {
	Time     string `json:"time"`
	Operator string `json:"operator"`
	Action   string `json:"action"`
	Disk     string `json:"disk,omitempty"`
	Result   string `json:"result"`
}

// Log appends an entry. A journal that cannot be written refuses the action
// that called it: an unrecorded erase is worse than no erase.
func (j *Journal) Log(operator, action, disk, result string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now
	if j.Now != nil {
		now = j.Now
	}
	b, err := json.Marshal(Entry{Time: now().UTC().Format(time.RFC3339), Operator: oneLine(operator), Action: action, Disk: disk, Result: oneLine(result)})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(j.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("journal: %w", err)
	}
	return f.Close()
}

// Report is what the read-only inventory writes: the hardware as the installer
// reads it, nothing from the disks' contents beyond filesystem names.
type Report struct {
	Time     string             `json:"time"`
	Hostname string             `json:"hostname"`
	Hardware installer.Hardware `json:"hardware"`
}

// BuildReport reads the machine. It runs no write: Detect only reads /proc,
// /sys, /dev/disk/by-id and `lsblk`.
func BuildReport(ctx context.Context, hw func(context.Context) (installer.Hardware, error), now time.Time) (Report, error) {
	h, err := hw(ctx)
	host, _ := os.Hostname()
	return Report{Time: now.UTC().Format(time.RFC3339), Hostname: host, Hardware: h}, err
}

// Text renders the report for a console. Control characters from the hardware
// (a model name is firmware-supplied) are dropped.
func (r Report) Text() string {
	var b strings.Builder
	h := r.Hardware
	boot := "BIOS"
	if h.UEFI {
		boot = "UEFI"
	}
	fmt.Fprintf(&b, "%s  %s\n%s, %d MiB RAM, boot %s, AVX %v, AES-NI %v\n", oneLine(r.Hostname), r.Time, oneLine(h.CPUModel), h.MemBytes>>20, boot, h.AVX, h.AESNI)
	for _, n := range h.NICs {
		fmt.Fprintf(&b, "  nic %s %s up=%v\n", oneLine(n.Name), n.MAC, n.Up)
	}
	for i, d := range h.Disks {
		fmt.Fprintf(&b, "  disk %d: %s  %d GB  %s  serial %s  removable=%v in-use=%v  holds: %s\n", i+1,
			d.Path, d.SizeBytes/1_000_000_000, oneLine(d.Model), oneLine(d.Confirm()), d.Removable, d.InUse, oneLine(strings.Join(d.Contents, ", ")))
	}
	return b.String()
}

// WriteReport saves the report as JSON, 0600, where the operator can fetch it.
func WriteReport(path string, r Report) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// CheckErase is the one gate in front of every write to a disk: the disk must
// be one the machine reports, not the medium this was booted from, and the
// person must have retyped its serial (or by-id tail, when it has none).
func CheckErase(hw installer.Hardware, byID, typed string) (installer.Disk, error) {
	for _, d := range hw.Disks {
		if d.ByID != byID {
			continue
		}
		switch {
		case d.Removable:
			return d, fmt.Errorf("disk %s is removable: probably the key this was booted from", d.Path)
		case d.InUse:
			return d, fmt.Errorf("disk %s has a mounted partition: it is in use by the live system", d.Path)
		case strings.TrimSpace(typed) != d.Confirm():
			// The expected value is not repeated: it is on screen, and a refusal that
			// spelled it out would turn the check into a formality.
			return d, fmt.Errorf("the serial retyped for %s does not match the disk's", d.Path)
		}
		return d, nil
	}
	return installer.Disk{}, fmt.Errorf("disk %q is not one this machine reports", byID)
}

// Partitions of a disk that boot repair needs.
type Partitions struct{ ESP, Root string }

// FindPartitions reads the disk's layout with lsblk and returns the vfat ESP
// (UEFI only) and the ext4 root the installer lays down.
func FindPartitions(ctx context.Context, run Runner, d installer.Disk, uefi bool) (Partitions, error) {
	out, err := run(ctx, "lsblk", "-J", "-o", "PATH,FSTYPE,TYPE", d.Path)
	if err != nil {
		return Partitions{}, fmt.Errorf("lsblk %s: %w", d.Path, err)
	}
	type node struct {
		Path, Fstype, Type string
		Children           []node
	}
	var doc struct{ Blockdevices []node }
	if err := json.Unmarshal(out, &doc); err != nil {
		return Partitions{}, fmt.Errorf("lsblk output: %w", err)
	}
	// Any depth: in a mirror the ext4 root sits on an md device under the partitions.
	var p Partitions
	var walk func(n node)
	walk = func(n node) {
		switch n.Fstype {
		case "vfat":
			if p.ESP == "" {
				p.ESP = n.Path
			}
		case "ext4":
			if p.Root == "" {
				p.Root = n.Path
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, bd := range doc.Blockdevices {
		walk(bd)
	}
	if p.Root == "" || (uefi && p.ESP == "") {
		return p, errors.New("no ext4 root (and, in UEFI, no vfat ESP) found on the disk: boot repair has nothing to repair, reinstall instead")
	}
	return p, nil
}

const target = "/mnt/hearthrack-target"

// RepairBoot reinstalls GRUB on a node whose disk still holds its system:
// mounts the root (and ESP), chroots, grub-install and update-grub, unmounts.
// Any step failing stops the sequence, the mounts are undone, and the error
// carries the step.
func RepairBoot(ctx context.Context, run Runner, hw installer.Hardware, d installer.Disk, p Partitions) error {
	steps := [][]string{
		{"mkdir", "-p", target},
		{"mount", p.Root, target},
	}
	if hw.UEFI {
		steps = append(steps, []string{"mount", p.ESP, target + "/boot/efi"})
	}
	for _, m := range []string{"dev", "proc", "sys"} {
		// rbind brings /dev/pts and efivars along; rslave keeps the later umount -R from
		// propagating back and unmounting the live system's own mounts.
		steps = append(steps, []string{"mount", "--rbind", "/" + m, target + "/" + m}, []string{"mount", "--make-rslave", target + "/" + m})
	}
	if hw.UEFI {
		steps = append(steps, []string{"chroot", target, "grub-install", "--target=x86_64-efi", "--efi-directory=/boot/efi", "--bootloader-id=ubuntu", "--recheck"})
	} else {
		steps = append(steps, []string{"chroot", target, "grub-install", d.Path})
	}
	steps = append(steps, []string{"chroot", target, "update-grub"})
	var failed error
	for _, s := range steps {
		if out, err := run(ctx, s[0], s[1:]...); err != nil {
			failed = fmt.Errorf("%s: %w: %s", strings.Join(s, " "), err, oneLine(string(out)))
			break
		}
	}
	// Undo the mounts whatever happened: the live system must not keep the disk busy.
	if out, err := run(context.WithoutCancel(ctx), "umount", "-R", target); err != nil && failed == nil {
		failed = fmt.Errorf("umount -R %s: %w: %s (the root may still be mounted read-write: restart before anything else)", target, err, oneLine(string(out)))
	}
	return failed
}

// Env is what the menu needs from the outside.
type Env struct {
	Hardware func(context.Context) (installer.Hardware, error)
	Run      Runner
	Journal  *Journal
	Now      func() time.Time
	// ReportPath is where option 4 saves the JSON report (RAM: the live system's /run).
	ReportPath string
	// Reinstall hands over to the installer's text assistant, which has its own
	// serial retype (installer.BuildPlan); the rescue adds no second way to erase.
	Reinstall func(ctx context.Context) error
}

// RunMenu is the console menu. It returns when the input ends, the person
// chooses 0, or a reinstallation has been started.
func RunMenu(ctx context.Context, in io.Reader, out io.Writer, env Env) error {
	r := bufio.NewReader(in)
	say := func(f string, a ...any) { _, _ = fmt.Fprintf(out, f+"\n", a...) }
	ask := func(p string) (string, error) {
		_, _ = fmt.Fprint(out, p+": ")
		l, err := r.ReadString('\n')
		if err != nil && l == "" {
			return "", err
		}
		return strings.TrimSpace(l), nil
	}
	now := env.Now
	if now == nil {
		now = time.Now
	}
	say("\n=== Hearthrack rescue ===\nNothing is written to a disk without you retyping its serial.")
	op, err := ask("Your name (kept in the rescue journal)")
	if err != nil {
		return err
	}
	if op == "" {
		op = "unknown"
	}
	logf := func(action, disk, res string) {
		if err := env.Journal.Log(op, action, disk, res); err != nil {
			say("  warning: %v", err)
		}
	}
	for {
		say("\n1) Inventory (read only)   2) Repair the boot of a node   3) Reinstall the node   4) Save a report   0) Quit")
		c, err := ask("Choice")
		if err != nil {
			return err
		}
		switch c {
		case "0":
			return nil
		case "1", "4":
			rep, err := BuildReport(ctx, env.Hardware, now())
			say("%s", rep.Text())
			if err != nil {
				say("  incomplete: %v", oneLine(err.Error()))
			}
			if c == "4" {
				if err := WriteReport(env.ReportPath, rep); err != nil {
					say("  could not save the report: %v", err)
				} else {
					say("  report saved in %s (RAM: copy it out before you restart)", env.ReportPath)
					logf("report", "", "saved")
				}
			} else {
				logf("inventory", "", "shown")
			}
		case "2":
			if err := repair(ctx, op, ask, say, env, logf); err != nil {
				return err
			}
		case "3":
			// Journalled before the hand-over: the installer's own confirmation follows.
			if err := env.Journal.Log(op, "reinstall", "", "handed to the installer assistant"); err != nil {
				say("  refused: %v", err)
				continue
			}
			rerr := env.Reinstall(ctx)
			res := "assistant finished"
			if rerr != nil {
				res = "assistant ended: " + rerr.Error()
			}
			logf("reinstall", "", res)
			return rerr
		default:
			say("  %q is not a choice.", oneLine(c))
		}
	}
}

func repair(ctx context.Context, op string, ask func(string) (string, error), say func(string, ...any), env Env, logf func(a, d, r string)) error {
	hw, err := env.Hardware(ctx)
	if err != nil {
		say("  %v", oneLine(err.Error()))
		return nil
	}
	say("%s", Report{Hardware: hw}.Text())
	n, err := ask("Disk number to repair the boot of (empty: back)")
	if err != nil {
		return err
	}
	var i int
	if _, e := fmt.Sscanf(n, "%d", &i); e != nil || i < 1 || i > len(hw.Disks) {
		return nil
	}
	pick := hw.Disks[i-1]
	typed, err := ask("Retype the serial of " + pick.Path + " to allow writing to it")
	if err != nil {
		return err
	}
	d, err := CheckErase(hw, pick.ByID, typed)
	if err != nil {
		say("  refused: %v", err)
		logf("repair-boot", pick.ByID, "refused")
		return nil
	}
	p, err := FindPartitions(ctx, env.Run, d, hw.UEFI)
	if err != nil {
		say("  %v", oneLine(err.Error()))
		logf("repair-boot", d.ByID, "nothing to repair")
		return nil
	}
	// The line is on disk before the write, so a crash mid-repair leaves a trace.
	if err := env.Journal.Log(op, "repair-boot", d.ByID, "started"); err != nil {
		say("  refused: %v", err)
		return nil
	}
	if err := RepairBoot(ctx, env.Run, hw, d, p); err != nil {
		say("  failed: %v", oneLine(err.Error()))
		logf("repair-boot", d.ByID, "failed")
		return nil
	}
	say("  boot repaired. Restart the machine without the USB key.")
	logf("repair-boot", d.ByID, "done")
	return nil
}

// ReportFile is the default report location on the live system.
func ReportFile() string { return filepath.Join("/run", "hearthrack-rescue-report.json") }

// oneLine drops control characters, newlines included: text from the hardware
// or the person goes to a terminal and to a line-based journal.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}
