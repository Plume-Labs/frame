package installer

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func consoleServer(t *testing.T, doc *string) *Server {
	t.Helper()
	hw := detect(t, false)
	return &Server{
		Hardware: func(context.Context) (Hardware, error) { return hw, nil },
		Start:    func(_ context.Context, d string) error { *doc = d; return nil },
	}
}

// Disk numbers follow the order Detect returns them in; find the SSD's.
func diskNumber(t *testing.T, srv *Server, byID string) string {
	t.Helper()
	hw, _ := srv.Hardware(context.Background())
	for i, d := range hw.Disks {
		if d.ByID == byID {
			return string(rune('1' + i))
		}
	}
	t.Fatalf("disk %s not found", byID)
	return ""
}

func TestConsoleInstallsAfterTheTypedConfirmation(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	in := strings.Join([]string{
		"", "tacos", "1", diskNumber(t, srv, ssdID), "2012E2A5B6C1",
		"static", "192.0.2.201/24", "192.0.2.1", "192.0.2.1", testKey, "", "ERASE", "",
	}, "\n")
	var out bytes.Buffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.HasPrefix(doc, "#cloud-config") || !strings.Contains(doc, ssdID) {
		t.Errorf("Start got %q", doc)
	}
	if !strings.Contains(out.String(), "ERASE /dev/sda") {
		t.Error("the summary did not say what is erased")
	}
}

func TestConsoleDoesNothingWithoutErase(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	in := strings.Join([]string{
		"", "tacos", "0", diskNumber(t, srv, ssdID), "2012E2A5B6C1",
		"static", "192.0.2.201/24", "192.0.2.1", "192.0.2.1", testKey, "", "yes",
	}, "\n") + "\n"
	var out bytes.Buffer
	// "yes" is not ERASE: it starts over, and the input then ends (EOF is an error, not a loop).
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err == nil {
		t.Error("expected the input to end")
	}
	if doc != "" || !strings.Contains(out.String(), "Not confirmed") {
		t.Errorf("started=%v, output lacks the refusal:\n%s", doc != "", out.String())
	}
}

func TestConsoleRefusesAWrongSerialAndRestarts(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	disk := diskNumber(t, srv, ssdID)
	in := strings.Join([]string{
		"", "tacos", "0", disk, "wrong", "dhcp", testKey, "",
		"", "tacos", "0", disk, "2012E2A5B6C1", "dhcp", testKey, "", "ERASE",
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Refused") || doc == "" {
		t.Errorf("refused=%v started=%v", strings.Contains(out.String(), "Refused"), doc != "")
	}
	if strings.Contains(out.String(), "ZC1ABC") && !strings.Contains(out.String(), "serial ZC1ABC") {
		t.Error("unexpected serial in the output")
	}
}

func TestConsoleSaysWhatItIgnoresAndRefusesAnUnusableDisk(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	live := diskNumber(t, srv, "/dev/disk/by-id/ata-LIVE_LIVE1")
	in := strings.Join([]string{"", "tacos", "9", live + " x", "LIVE1", "dhcp", testKey, ""}, "\n") + "\n"
	var out bytes.Buffer
	_ = RunConsole(context.Background(), strings.NewReader(in), &out, srv)
	o := out.String()
	for _, want := range []string{`"9" is not a role number`, `"x" is not a disk number`, "mounted partition"} {
		if !strings.Contains(o, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	if doc != "" {
		t.Error("an in-use disk started an installation")
	}
}

func TestConsoleMirrorOfTwoDisks(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	one := diskNumber(t, srv, ssdID)
	two := diskNumber(t, srv, "/dev/disk/by-id/ata-ST4000_ZC1ABC")
	in := strings.Join([]string{"", "tacos", "0", one + " " + two, "2012E2A5B6C1", "ZC1ABC", "dhcp", testKey, "", "ERASE"}, "\n") + "\n"
	var out bytes.Buffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(doc, ssdID) || !strings.Contains(doc, "ZC1ABC") {
		t.Error("a mirror must name both disks")
	}
}

func TestConsoleReportsAFailedStartAndStops(t *testing.T) {
	hw := detect(t, false)
	srv := &Server{
		Hardware: func(context.Context) (Hardware, error) { return hw, nil },
		Start:    func(context.Context, string) error { return errors.New("restart timed out") },
	}
	in := strings.Join([]string{"", "tacos", "0", "1", "2012E2A5B6C1", "dhcp", testKey, "", "ERASE"}, "\n") + "\n"
	var out bytes.Buffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err == nil {
		t.Fatal("a failed Start must be returned")
	}
	if !strings.Contains(out.String(), "Failed: restart timed out") {
		t.Errorf("the person is not told:\n%s", out.String())
	}
}

func TestCleanDropsEscapeSequences(t *testing.T) {
	if got := clean("evil\x1b[2Jdisk\r\n"); got != "evil[2Jdisk" {
		t.Errorf("clean = %q", got)
	}
}

func TestConsoleAsksKeyboardFirstAndCarriesLayoutAndSecurityKeys(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	var switched []string
	srv.Keymap = func(l string) error { switched = append(switched, l); return nil }
	in := strings.Join([]string{
		"FR", "tacos", "0", diskNumber(t, srv, ssdID), "2012E2A5B6C1", "dhcp", testKey,
		u2fTestKeyA, u2fTestKeyB, "", "ERASE",
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(switched) != 1 || switched[0] != "fr" {
		t.Errorf("keymap switched = %v, want [fr] before anything else is typed", switched)
	}
	if !strings.Contains(doc, "layout: fr") || !strings.Contains(doc, "pam_u2f") || !strings.Contains(doc, "libpam-u2f") {
		t.Error("the document lacks the layout or the console key login")
	}
	if !strings.Contains(out.String(), "Keyboard layout: fr") || !strings.Contains(out.String(), "2 security key") {
		t.Errorf("the summary does not show them:\n%s", out.String())
	}
}

func TestConsoleRefusesAKeyboardOutsideTheList(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	srv.Keymap = func(l string) error { t.Errorf("Keymap was given %q", l); return nil }
	in := strings.Join([]string{"xx", "tacos", "0", diskNumber(t, srv, ssdID), "2012E2A5B6C1", "dhcp", testKey, ""}, "\n") + "\n"
	var out bytes.Buffer
	_ = RunConsole(context.Background(), strings.NewReader(in), &out, srv)
	if !strings.Contains(out.String(), "Refused") || doc != "" {
		t.Errorf("refused=%v started=%v", strings.Contains(out.String(), "Refused"), doc != "")
	}
}

func TestConsoleKeepsTheCredentialsAfterARefusal(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	disk := diskNumber(t, srv, ssdID)
	in := strings.Join([]string{
		"", "tacos", "0", disk, "wrong", "dhcp", testKey, u2fTestKeyA, "", // refused: wrong serial
		"", "tacos", "0", disk, "2012E2A5B6C1", "dhcp", testKey, "y", "ERASE",
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(doc, "pam_u2f") {
		t.Error("the credentials typed before the refusal were lost")
	}
}

func TestConsoleStopsAtFourCredentialsAndRefusesAMalformedOne(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	disk := diskNumber(t, srv, ssdID)
	five := []string{u2fTestKeyA, u2fTestKeyB, u2fTestKeyA, u2fTestKeyB}
	// Four are read without an empty line; the next line is the ERASE answer, not a fifth credential.
	in := strings.Join(append(append([]string{"", "tacos", "0", disk, "2012E2A5B6C1", "dhcp", testKey}, five...), "ERASE"), "\n") + "\n"
	var out bytes.Buffer
	_ = RunConsole(context.Background(), strings.NewReader(in), &out, srv)
	if strings.Count(out.String(), "Credential ") != 4 {
		t.Errorf("asked for more or fewer than four credentials:\n%s", out.String())
	}
	bad := strings.Join([]string{"", "tacos", "0", disk, "2012E2A5B6C1", "dhcp", testKey, "not-a-credential", ""}, "\n") + "\n"
	out.Reset()
	_ = RunConsole(context.Background(), strings.NewReader(bad), &out, srv)
	if !strings.Contains(out.String(), "Refused") || doc != "" && strings.Contains(doc, "not-a-credential") {
		t.Errorf("a malformed credential was not refused:\n%s", out.String())
	}
}

func TestConsoleInputEndingInTheCredentialLoopIsAnErrorNotALoop(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	in := strings.Join([]string{"", "tacos", "0", diskNumber(t, srv, ssdID), "2012E2A5B6C1", "dhcp", testKey, u2fTestKeyA}, "\n") + "\n"
	var out bytes.Buffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err == nil || doc != "" {
		t.Errorf("err=%v started=%v", err, doc != "")
	}
}

func TestConsoleAndPageShareTheOneInstallationLock(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	hw, _ := srv.Hardware(context.Background())
	plan, err := BuildPlan(hw, answers(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Run(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if status, err := srv.Run(context.Background(), plan); err == nil || status != 409 {
		t.Errorf("second run: %d, %v", status, err)
	}
}

// syncBuffer is a bytes.Buffer the console's notice goroutine and the test can share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Seen on 27/12: an installation started from the page left tty8 asking for
// a keyboard layout, as if nothing was happening to the disk.
func TestConsoleSaysWhenThePageStartedTheInstallation(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	inR, inW := io.Pipe()
	defer func() { _ = inW.Close() }()
	var out syncBuffer
	go func() { _ = RunConsole(context.Background(), inR, &out, srv) }()
	hw, _ := srv.Hardware(context.Background())
	plan, err := BuildPlan(hw, answers(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Run(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200 && !strings.Contains(out.String(), "started from the page"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(out.String(), "started from the page") {
		t.Fatalf("the console did not say the page started the installation:\n%s", out.String())
	}
}

func TestConsoleOwnInstallationIsNotReportedAsThePages(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	in := strings.Join([]string{
		"", "tacos", "1", diskNumber(t, srv, ssdID), "2012E2A5B6C1",
		"static", "192.0.2.201/24", "192.0.2.1", "192.0.2.1", testKey, "", "ERASE", "",
	}, "\n")
	var out syncBuffer
	if err := RunConsole(context.Background(), strings.NewReader(in), &out, srv); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(out.String(), "started from the page") {
		t.Errorf("the console's own installation was reported as the page's:\n%s", out.String())
	}
}

// The new-cluster question is asked only when the medium carries the bundle
// and the role is a control plane, and the answer reaches the document.
func TestConsoleAsksForANewClusterOnlyWhenItCanStartOne(t *testing.T) {
	for _, c := range []struct {
		name     string
		bundle   bool
		role     string
		asked    bool
		answer   string
		nodeZero bool
	}{
		{"bundle, control plane, yes", true, "1", true, "yes", true},
		{"bundle, control plane, default", true, "1", true, "", false},
		{"bundle, worker", true, "3", false, "", false},
		{"no bundle, control plane", false, "1", false, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var doc string
			srv := consoleServer(t, &doc)
			hw, _ := srv.Hardware(context.Background())
			hw.NodeZero = c.bundle
			srv.Hardware = func(context.Context) (Hardware, error) { return hw, nil }
			lines := []string{"", "tacos", c.role}
			if c.asked {
				lines = append(lines, c.answer)
			}
			if c.nodeZero {
				lines = append(lines, "") // no console name
			}
			lines = append(lines, diskNumber(t, srv, ssdID), "2012E2A5B6C1",
				"static", "192.0.2.201/24", "192.0.2.1", "192.0.2.1", testKey, "", "ERASE", "")
			var out syncBuffer
			if err := RunConsole(context.Background(), strings.NewReader(strings.Join(lines, "\n")), &out, srv); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if got := strings.Contains(out.String(), "Start a NEW cluster"); got != c.asked {
				t.Errorf("asked = %v, want %v\n%s", got, c.asked, out.String())
			}
			if got := strings.Contains(doc, "node-zero"); got != c.nodeZero {
				t.Errorf("document copies the node-zero bundle = %v, want %v", got, c.nodeZero)
			}
		})
	}
}

// A console start that fails before anything starts (a plan that does not
// render: 422) must not count as the console's: an installation started from
// the page afterwards is still announced on tty8.
func TestAFailedConsoleStartDoesNotHideThePagesInstallation(t *testing.T) {
	var doc string
	srv := consoleServer(t, &doc)
	inR, inW := io.Pipe()
	defer func() { _ = inW.Close() }()
	var out syncBuffer
	go func() { _ = RunConsole(context.Background(), inR, &out, srv) }()
	if status, err := srv.start(context.Background(), Plan{}, "console"); err == nil || status != 422 {
		t.Fatalf("an empty plan started: %d %v", status, err)
	}
	if by := srv.StartedBy(); by != "" {
		t.Fatalf("a failed start was recorded as started by %q", by)
	}
	hw, _ := srv.Hardware(context.Background())
	plan, err := BuildPlan(hw, answers(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Run(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200 && !strings.Contains(out.String(), "started from the page"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(out.String(), "started from the page") {
		t.Fatalf("the page's installation was not announced after a failed console start:\n%s", out.String())
	}
}

// A name is asked for a new cluster only, publishing only with a name, and
// both default to the closed choice.
func TestConsoleAsksForTheConsoleNameAndPublishesOnlyWhenTold(t *testing.T) {
	for _, c := range []struct {
		name    string
		answers []string
		conf    string
		says    string
	}{
		{"no name", []string{""}, "", "http://localhost:8080"},
		{"name, default", []string{"console.example.com", ""}, "name=console.example.com\npublish=false\n", "loopback only"},
		{"name, published", []string{"console.example.com", "yes"}, "name=console.example.com\npublish=true\n", "OPEN TO THE NETWORK: port 443 on every address of this machine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var doc string
			srv := consoleServer(t, &doc)
			hw, _ := srv.Hardware(context.Background())
			hw.NodeZero = true
			srv.Hardware = func(context.Context) (Hardware, error) { return hw, nil }
			lines := append([]string{"", "tacos", "1", "yes"}, c.answers...)
			lines = append(lines, diskNumber(t, srv, ssdID), "2012E2A5B6C1",
				"static", "192.0.2.201/24", "192.0.2.1", "192.0.2.1", testKey, "", "ERASE", "")
			var out syncBuffer
			if err := RunConsole(context.Background(), strings.NewReader(strings.Join(lines, "\n")), &out, srv); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if !strings.Contains(out.String(), c.says) {
				t.Errorf("the summary does not say %q\n%s", c.says, out.String())
			}
			if c.conf == "" {
				if strings.Contains(doc, "console.conf") {
					t.Error("a console.conf is written without a name")
				}
			} else if !strings.Contains(doc, base64.StdEncoding.EncodeToString([]byte(c.conf))) {
				t.Errorf("the document does not write %q", c.conf)
			}
		})
	}
}
