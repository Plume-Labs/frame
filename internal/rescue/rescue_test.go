package rescue

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Plume-Labs/frame/internal/installer"
)

func hw() installer.Hardware {
	return installer.Hardware{UEFI: true, Disks: []installer.Disk{
		{ByID: "/dev/disk/by-id/ata-A", Path: "/dev/sda", Serial: "SER-A", SizeBytes: 500e9},
		{ByID: "/dev/disk/by-id/usb-K", Path: "/dev/sdb", Serial: "SER-K", Removable: true},
		{ByID: "/dev/disk/by-id/ata-M", Path: "/dev/sdc", Serial: "SER-M", InUse: true},
	}}
}

func TestCheckEraseNeedsTheRetypedSerial(t *testing.T) {
	for _, c := range []struct{ id, typed string }{
		{"/dev/disk/by-id/ata-A", ""}, {"/dev/disk/by-id/ata-A", "ser-a"}, {"/dev/disk/by-id/ata-A", "SER-K"},
		{"/dev/disk/by-id/usb-K", "SER-K"}, {"/dev/disk/by-id/ata-M", "SER-M"}, {"/dev/disk/by-id/ghost", "x"},
	} {
		if _, err := CheckErase(hw(), c.id, c.typed); err == nil {
			t.Errorf("CheckErase(%s, %q) accepted", c.id, c.typed)
		}
	}
	if _, err := CheckErase(hw(), "/dev/disk/by-id/ata-A", " SER-A "); err != nil {
		t.Errorf("right serial refused: %v", err)
	}
}

func TestRefusalDoesNotRevealTheSerial(t *testing.T) {
	_, err := CheckErase(hw(), "/dev/disk/by-id/ata-A", "nope")
	if err == nil || strings.Contains(err.Error(), "SER-A") {
		t.Fatalf("refusal must not spell the serial out: %v", err)
	}
}

type recorder struct {
	calls []string
	fail  string
}

func (r *recorder) run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, line)
	if name == "lsblk" {
		return []byte(`{"blockdevices":[{"path":"/dev/sda","fstype":null,"type":"disk","children":[
			{"path":"/dev/sda1","fstype":"vfat","type":"part"},{"path":"/dev/sda2","fstype":"ext4","type":"part"}]}]}`), nil
	}
	if r.fail != "" && strings.Contains(line, r.fail) {
		return []byte("boom\nsecond line"), os.ErrInvalid
	}
	return nil, nil
}

func menu(t *testing.T, input string, rec *recorder, reinstalled *bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	var out bytes.Buffer
	env := Env{
		Hardware: func(context.Context) (installer.Hardware, error) { return hw(), nil },
		Run:      rec.run, Journal: &Journal{Path: filepath.Join(dir, "j"), Now: func() time.Time { return time.Unix(0, 0) }},
		Now: func() time.Time { return time.Unix(0, 0) }, ReportPath: filepath.Join(dir, "report.json"),
		Reinstall: func(context.Context) error { *reinstalled = true; return nil },
	}
	if err := RunMenu(context.Background(), strings.NewReader(input), &out, env); err != nil && err.Error() != "EOF" {
		t.Fatal(err)
	}
	j, _ := os.ReadFile(env.Journal.Path)
	return out.String(), string(j)
}

func TestInventoryIsJournalledAndSavesNoDiskData(t *testing.T) {
	out, j := menu(t, "Ana\n1\n0\n", &recorder{}, new(bool))
	if !strings.Contains(out, "SER-A") || !strings.Contains(j, `"action":"inventory"`) || !strings.Contains(j, `"operator":"Ana"`) {
		t.Fatalf("out=%s journal=%s", out, j)
	}
}

func TestRepairRefusedWithoutTheSerial(t *testing.T) {
	rec := &recorder{}
	_, j := menu(t, "Ana\n2\n1\nwrong\n0\n", rec, new(bool))
	if len(rec.calls) != 0 {
		t.Fatalf("a refused repair ran commands: %v", rec.calls)
	}
	if !strings.Contains(j, `"result":"refused"`) {
		t.Fatalf("refusal not journalled: %s", j)
	}
}

func TestRepairRunsGrubInAChrootThenUnmounts(t *testing.T) {
	rec := &recorder{}
	_, j := menu(t, "Ana\n2\n1\nSER-A\n0\n", rec, new(bool))
	all := strings.Join(rec.calls, "\n")
	for _, want := range []string{"mount /dev/sda2 /mnt/hearthrack-target", "mount /dev/sda1 /mnt/hearthrack-target/boot/efi", "chroot /mnt/hearthrack-target grub-install --target=x86_64-efi", "chroot /mnt/hearthrack-target update-grub"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	if last := rec.calls[len(rec.calls)-1]; !strings.HasPrefix(last, "umount -R") {
		t.Errorf("last call %q is not the unmount", last)
	}
	if !strings.Contains(j, `"result":"started"`) || !strings.Contains(j, `"result":"done"`) {
		t.Errorf("journal: %s", j)
	}
}

func TestFailedRepairStopsAndStillUnmounts(t *testing.T) {
	rec := &recorder{fail: "grub-install"}
	_, j := menu(t, "Ana\n2\n1\nSER-A\n0\n", rec, new(bool))
	all := strings.Join(rec.calls, "\n")
	if strings.Contains(all, "update-grub") {
		t.Error("update-grub ran after grub-install failed")
	}
	if !strings.HasSuffix(all, "umount -R /mnt/hearthrack-target") || !strings.Contains(j, `"result":"failed"`) {
		t.Errorf("calls:\n%s\njournal: %s", all, j)
	}
}

func TestReinstallHandsOverToTheInstallerAndIsJournalled(t *testing.T) {
	var done bool
	_, j := menu(t, "Ana\n3\n", &recorder{}, &done)
	if !done || !strings.Contains(j, `"action":"reinstall"`) {
		t.Fatalf("handed over=%v journal=%s", done, j)
	}
}

func TestUnwritableJournalRefusesTheReinstall(t *testing.T) {
	var done bool
	var out bytes.Buffer
	env := Env{Hardware: func(context.Context) (installer.Hardware, error) { return hw(), nil }, Run: (&recorder{}).run,
		Journal: &Journal{Path: "/nonexistent-dir/j"}, ReportPath: "/dev/null", Reinstall: func(context.Context) error { done = true; return nil }}
	_ = RunMenu(context.Background(), strings.NewReader("Ana\n3\n0\n"), &out, env)
	if done {
		t.Fatal("reinstall started although nothing could be journalled")
	}
}

func TestJournalCarriesNoSecretAndOneLinePerAction(t *testing.T) {
	j := &Journal{Path: filepath.Join(t.TempDir(), "j")}
	_ = j.Log("Ana\nforged", "repair-boot", "/dev/disk/by-id/ata-A", "done\x1b[31m")
	b, _ := os.ReadFile(j.Path)
	if strings.Count(string(b), "\n") != 1 || strings.ContainsRune(string(b), 0x1b) {
		t.Fatalf("journal line not sanitised: %q", b)
	}
	if info, _ := os.Stat(j.Path); info.Mode().Perm() != 0o600 {
		t.Errorf("journal mode %v", info.Mode().Perm())
	}
}

func TestFindPartitionsRefusesADiskWithoutASystem(t *testing.T) {
	run := func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"blockdevices":[{"path":"/dev/sda","type":"disk","children":[]}]}`), nil
	}
	if _, err := FindPartitions(context.Background(), run, installer.Disk{Path: "/dev/sda"}, true); err == nil {
		t.Fatal("an empty disk was offered for repair")
	}
}

func TestRepairInBIOSInstallsGrubOnTheDisk(t *testing.T) {
	rec := &recorder{}
	h := hw()
	h.UEFI = false
	d := h.Disks[0]
	if err := RepairBoot(context.Background(), rec.run, h, d, Partitions{Root: "/dev/sda2"}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(rec.calls, "\n")
	if !strings.Contains(all, "grub-install /dev/sda") || strings.Contains(all, "efi") {
		t.Errorf("calls:\n%s", all)
	}
}

func TestUnmountFailureIsReported(t *testing.T) {
	rec := &recorder{fail: "umount"}
	if err := RepairBoot(context.Background(), rec.run, hw(), hw().Disks[0], Partitions{Root: "/dev/sda2", ESP: "/dev/sda1"}); err == nil || !strings.Contains(err.Error(), "still be mounted") {
		t.Fatalf("a failed unmount was not reported: %v", err)
	}
}

func TestBindMountsAreRecursiveAndSlave(t *testing.T) {
	rec := &recorder{}
	_ = RepairBoot(context.Background(), rec.run, hw(), hw().Disks[0], Partitions{Root: "/dev/sda2", ESP: "/dev/sda1"})
	all := strings.Join(rec.calls, "\n")
	for _, w := range []string{"mount --rbind /sys " + target + "/sys", "mount --make-rslave " + target + "/dev"} {
		if !strings.Contains(all, w) {
			t.Errorf("missing %q", w)
		}
	}
}

func TestFindPartitionsSeesARootUnderAMirror(t *testing.T) {
	run := func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"blockdevices":[{"path":"/dev/sda","type":"disk","children":[
			{"path":"/dev/sda1","fstype":"vfat","type":"part"},
			{"path":"/dev/sda2","fstype":"linux_raid_member","type":"part","children":[{"path":"/dev/md0","fstype":"ext4","type":"raid1"}]}]}]}`), nil
	}
	p, err := FindPartitions(context.Background(), run, installer.Disk{Path: "/dev/sda"}, true)
	if err != nil || p.Root != "/dev/md0" || p.ESP != "/dev/sda1" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestUnreadableJournalRefusesTheRepair(t *testing.T) {
	var out bytes.Buffer
	rec := &recorder{}
	env := Env{Hardware: func(context.Context) (installer.Hardware, error) { return hw(), nil }, Run: rec.run,
		Journal: &Journal{Path: "/nonexistent-dir/j"}, ReportPath: "/dev/null", Reinstall: func(context.Context) error { return nil }}
	_ = RunMenu(context.Background(), strings.NewReader("Ana\n2\n1\nSER-A\n0\n"), &out, env)
	for _, c := range rec.calls {
		if strings.HasPrefix(c, "mount") {
			t.Fatalf("a repair ran with no journal: %v", rec.calls)
		}
	}
}
