package storage

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

func bmc(serial, location string) hearthrackv1beta1.DriveInfo {
	return hearthrackv1beta1.DriveInfo{SerialNumber: serial, Location: location, Health: "OK", SizeGB: 1000}
}

func os(serial, path string) hearthrackv1beta1.ObservedDisk {
	return hearthrackv1beta1.ObservedDisk{SerialNumber: serial, Path: path, SizeGB: 1000, Occupancy: "free"}
}

// TestJoinFindsTheMaskedDisk is the ML350 G9, reduced to three disks: the
// BMC reports all three, the kernel sees two. The BMC says Health OK about
// all three — nothing in its own document admits the third is masked — so
// the only way this fact exists at all is the join.
func TestJoinFindsTheMaskedDisk(t *testing.T) {
	got := Join(
		[]hearthrackv1beta1.DriveInfo{bmc("HDDTST01", "1I:6:4"), bmc("HDDTST04", "2I:6:5"), bmc("HDDTST05", "2I:6:8")},
		[]hearthrackv1beta1.ObservedDisk{os("HDDTST01", "/dev/sdc"), os("HDDTST04", "/dev/sdd")},
	)
	if len(got) != 1 {
		t.Fatalf("got %d divergences, want 1: %+v", len(got), got)
	}
	if got[0].SerialNumber != "HDDTST05" {
		t.Errorf("SerialNumber = %q, want HDDTST05", got[0].SerialNumber)
	}
	if got[0].Reason != "bmc-only" {
		t.Errorf("Reason = %q, want bmc-only", got[0].Reason)
	}
}

func TestJoinReportsADiskTheBMCDoesNotKnow(t *testing.T) {
	got := Join(
		[]hearthrackv1beta1.DriveInfo{bmc("HDDTST01", "1I:6:4")},
		[]hearthrackv1beta1.ObservedDisk{os("HDDTST01", "/dev/sdc"), os("NVME123", "/dev/nvme0n1")},
	)
	if len(got) != 1 || got[0].SerialNumber != "NVME123" || got[0].Reason != "os-only" {
		t.Fatalf("got %+v, want one os-only divergence for NVME123", got)
	}
}

func TestJoinReportsASizeMismatch(t *testing.T) {
	b := bmc("HDDTST01", "1I:6:4")
	b.SizeGB = 1200
	o := os("HDDTST01", "/dev/sdc")
	o.SizeGB = 1000

	got := Join([]hearthrackv1beta1.DriveInfo{b}, []hearthrackv1beta1.ObservedDisk{o})
	if len(got) != 1 || got[0].Reason != "mismatch" {
		t.Fatalf("got %+v, want one mismatch", got)
	}
	if got[0].Detail == "" {
		t.Error("a mismatch with no detail says two numbers differ without saying which")
	}
}

func TestJoinIsSilentWhenBothSourcesAgree(t *testing.T) {
	got := Join(
		[]hearthrackv1beta1.DriveInfo{bmc("HDDTST01", "1I:6:4"), bmc("HDDTST04", "2I:6:5")},
		[]hearthrackv1beta1.ObservedDisk{os("HDDTST04", "/dev/sdd"), os("HDDTST01", "/dev/sdc")},
	)
	if len(got) != 0 {
		t.Fatalf("got %+v, want none — order is not a divergence", got)
	}
}

// TestJoinNeverMatchesTwoBlanks is the whole family of defects this lot
// exists to not repeat: a check that passes for a reason other than the one
// it names. Two empty serials are equal in Go, so a naive map join pairs a
// BMC drive whose serial the controller failed to read with an OS disk
// whose serial lsblk failed to read, and reports agreement between two
// disks that were never identified at all.
func TestJoinNeverMatchesTwoBlanks(t *testing.T) {
	got := Join(
		[]hearthrackv1beta1.DriveInfo{bmc("", "1I:6:4")},
		[]hearthrackv1beta1.ObservedDisk{os("", "/dev/sdc")},
	)
	if len(got) != 2 {
		t.Fatalf("got %d divergences, want 2 (one per unidentified disk): %+v", len(got), got)
	}
	reasons := map[string]bool{}
	for _, d := range got {
		reasons[d.Reason] = true
	}
	if !reasons["bmc-only"] || !reasons["os-only"] {
		t.Fatalf("got reasons %v, want both bmc-only and os-only", reasons)
	}
}

// TestJoinReportsAnEmptyOSListAsTotalDivergence: a node that lists no disk
// while its BMC lists some is a node blind to every drive, so every BMC
// drive comes back bmc-only. (The reverse is not symmetric, see
// TestJoinSaysNothingWhenTheBMCListsNoDrive.)
func TestJoinReportsAnEmptyOSListAsTotalDivergence(t *testing.T) {
	got := Join([]hearthrackv1beta1.DriveInfo{bmc("HDDTST01", "1I:6:4"), bmc("HDDTST04", "2I:6:5")}, nil)
	if len(got) != 2 {
		t.Fatalf("got %d divergences, want 2", len(got))
	}
}

// 32 BMC drives and 64 node disks, none shared: 96 divergences, where the CRD
// admits 64. The list must fit, and what it keeps must be the disks the node
// cannot see.
func TestJoinStaysWithinMaxItemsKeepingBMCOnlyFirst(t *testing.T) {
	bmc := make([]hearthrackv1beta1.DriveInfo, 0, 32)
	observed := make([]hearthrackv1beta1.ObservedDisk, 0, 64)
	for i := range 32 {
		bmc = append(bmc, hearthrackv1beta1.DriveInfo{SerialNumber: fmt.Sprintf("Z-BMC%02d", i), Location: fmt.Sprintf("1I:1:%d", i)})
	}
	for i := range 64 {
		observed = append(observed, hearthrackv1beta1.ObservedDisk{SerialNumber: fmt.Sprintf("A-OS%02d", i), Path: fmt.Sprintf("/dev/sd%d", i)})
	}
	got := Join(bmc, observed)
	if len(got) != MaxDivergences {
		t.Fatalf("got %d divergences, want %d", len(got), MaxDivergences)
	}
	bmcOnly := 0
	for _, d := range got {
		if d.Reason == "bmc-only" {
			bmcOnly++
		}
	}
	if bmcOnly != 32 {
		t.Fatalf("kept %d bmc-only divergences, want all 32 (they sort after the os-only ones, so a plain cut would drop them)", bmcOnly)
	}
}

func TestJoinClipsDetailToTheCRDLength(t *testing.T) {
	long := "/dev/" + strings.Repeat("p", 500)
	got := Join([]hearthrackv1beta1.DriveInfo{bmc("HDDTST01", "1I:6:4")}, []hearthrackv1beta1.ObservedDisk{{SerialNumber: "S1", Path: long}})
	if n := utf8.RuneCountInString(got[0].Detail); n > 256 {
		t.Fatalf("detail is %d characters, the CRD admits 256", n)
	}
}

// A BMC that lists no drive at all knows nothing about the node's disks; it
// is not one os-only divergence per disk.
func TestJoinSaysNothingWhenTheBMCListsNoDrive(t *testing.T) {
	observed := []hearthrackv1beta1.ObservedDisk{os("HDDTST01", "/dev/sda"), os("HDDTST02", "/dev/sdb")}
	for _, b := range [][]hearthrackv1beta1.DriveInfo{nil, {}} {
		if got := Join(b, observed); len(got) != 0 {
			t.Fatalf("got %+v, want no divergence from an empty BMC list", got)
		}
	}
}

func TestJoinToleratesSizeRounding(t *testing.T) {
	for _, c := range []struct {
		bmcGB, osGB int32
		agree       bool
	}{
		{499, 500, true},
		{1200, 1199, true},
		{32, 31, true},
		{4000, 3961, true}, // 1%
		{1000, 931, false}, // GB against GiB
		{1200, 1000, false},
		{4000, 3959, false}, // just past 1%
	} {
		b := bmc("HDDTST01", "1I:6:4")
		b.SizeGB = c.bmcGB
		o := os("HDDTST01", "/dev/sdc")
		o.SizeGB = c.osGB
		got := Join([]hearthrackv1beta1.DriveInfo{b}, []hearthrackv1beta1.ObservedDisk{o})
		if c.agree != (len(got) == 0) {
			t.Errorf("BMC %d GB, node %d GB: got %+v, want agreement=%v", c.bmcGB, c.osGB, got, c.agree)
		}
	}
}

func modelDisk(b hearthrackv1beta1.DriveInfo, model string, gb int32) hearthrackv1beta1.DriveInfo {
	b.Model, b.SizeGB = model, gb
	return b
}

func modelOS(o hearthrackv1beta1.ObservedDisk, model string, gb int32) hearthrackv1beta1.ObservedDisk {
	o.Model, o.SizeGB = model, gb
	return o
}

func reasons(ds []hearthrackv1beta1.DiskDivergence) map[string]int {
	r := map[string]int{}
	for _, d := range ds {
		r[d.Reason]++
	}
	return r
}

// A BMC drive whose serial the controller did not read, and the one node
// disk of the same model and size the BMC does not list, are one disk: no
// divergence on either side.
func TestJoinPairsASerialLessBMCDriveWithItsOnlyCandidate(t *testing.T) {
	got := Join(
		[]hearthrackv1beta1.DriveInfo{bmc("HDDTST01", "1I:6:1"), modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1199)},
		[]hearthrackv1beta1.ObservedDisk{os("HDDTST01", "/dev/sda"), modelOS(os("HDDTST02", "/dev/sdb"), " model-a ", 1200)},
	)
	if len(got) != 0 {
		t.Fatalf("got %+v, want the serial-less drive paired with its only candidate", got)
	}
}

// Every case where the pairing would be a guess keeps both divergences.
func TestJoinNeverGuessesBetweenCandidates(t *testing.T) {
	cases := map[string]struct {
		bmc      []hearthrackv1beta1.DriveInfo
		observed []hearthrackv1beta1.ObservedDisk
	}{
		"two identical node disks": {
			[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1200)},
			[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-A", 1200), modelOS(os("HDDTST03", "/dev/sdc"), "MODEL-A", 1200)},
		},
		"two serial-less BMC twins": {
			[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1200), modelDisk(bmc("", "1I:6:3"), "MODEL-A", 1200)},
			[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-A", 1200)},
		},
		"BMC twins each within tolerance of one disk": {
			[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1199), modelDisk(bmc("", "1I:6:3"), "MODEL-A", 1201)},
			[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-A", 1200)},
		},
		"empty model": {
			[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("", "1I:6:2"), "", 1200)},
			[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "", 1200)},
		},
		"zero size": {
			[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("", "1I:6:2"), "MODEL-A", 0)},
			[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-A", 0)},
		},
		"different model": {
			[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1200)},
			[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-B", 1200)},
		},
		"node disk without serial": {
			[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1200)},
			[]hearthrackv1beta1.ObservedDisk{modelOS(os("", "/dev/sdb"), "MODEL-A", 1200)},
		},
	}
	for name, c := range cases {
		r := reasons(Join(c.bmc, c.observed))
		if r["bmc-only"] != len(c.bmc) || r["os-only"] != len(c.observed) {
			t.Errorf("%s: got %v, want every disk still divergent", name, r)
		}
	}
}

// A BMC drive that has a serial never takes the model+size fallback: if the
// node does not see that serial, it is bmc-only, whatever look-alike the
// node shows.
func TestJoinFallbackIgnoresBMCDrivesWithASerial(t *testing.T) {
	got := Join(
		[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("HDDTST05", "1I:6:5"), "MODEL-A", 1200)},
		[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-A", 1200)},
	)
	if r := reasons(got); r["bmc-only"] != 1 || r["os-only"] != 1 {
		t.Fatalf("got %+v, want one bmc-only and one os-only", got)
	}
}

// The real shape: a bay of identical disks, every one matched by serial but
// the one whose serial the controller did not read. The disks matched by
// serial are not candidates, so the last one pairs.
func TestJoinPairsTheLastSerialLessDriveAmongIdenticalDisks(t *testing.T) {
	got := Join(
		[]hearthrackv1beta1.DriveInfo{modelDisk(bmc("HDDTST01", "1I:6:1"), "MODEL-A", 1200), modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1199)},
		[]hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST01", "/dev/sda"), "MODEL-A", 1200), modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-A", 1200)},
	)
	if len(got) != 0 {
		t.Fatalf("got %+v, want the serial-less drive paired with the one unlisted disk", got)
	}
}

// The pairing silences a divergence, so it must never silence a drive the
// BMC calls unhealthy, nor let its healthy twin be picked in its place.
func TestJoinNeverSuppressesAnUnhealthyDrive(t *testing.T) {
	drive := func(health string, why ...string) hearthrackv1beta1.DriveInfo {
		d := modelDisk(bmc("", "1I:6:2"), "MODEL-A", 1200)
		d.Health, d.StatusReasons = health, why
		return d
	}
	observed := []hearthrackv1beta1.ObservedDisk{modelOS(os("HDDTST02", "/dev/sdb"), "MODEL-A", 1200)}
	for name, b := range map[string][]hearthrackv1beta1.DriveInfo{
		"warning":                  {drive("Warning")},
		"critical":                 {drive("Critical")},
		"health not reported":      {drive("")},
		"OK with a failure reason": {drive("OK", "PredictiveFailure")},
		"unhealthy twin":           {drive("OK"), drive("Critical")},
	} {
		if r := reasons(Join(b, observed)); r["bmc-only"] != len(b) || r["os-only"] != 1 {
			t.Errorf("%s: got %v, want every disk still divergent", name, r)
		}
	}
	if got := Join([]hearthrackv1beta1.DriveInfo{drive("OK", "None")}, observed); len(got) != 0 {
		t.Errorf(`got %+v, want reason "None" to count as healthy`, got)
	}
}
