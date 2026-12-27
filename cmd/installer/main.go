// Command installer is the guided installation's local server: it runs in the
// live system booted from the Hearthrack ISO, serves the screens on loopback,
// and hands the autoinstall document the screens produce to subiquity.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Plume-Labs/frame/internal/installer"
	"github.com/Plume-Labs/frame/internal/rescue"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8099", "loopback address to serve on")
	out := flag.String("autoinstall", "/autoinstall.yaml", "where the autoinstall document is written")
	restart := flag.Bool("restart-subiquity", true,
		"restart subiquity after writing, so it starts non-interactively (false: dry run)")
	consoleTTY := flag.String("console", "",
		"also run the text assistant on this terminal (e.g. /dev/tty8), for screens that cannot show a page")
	root := flag.String("root", "/", "filesystem root to read the hardware from (tests)")
	mode := flag.String("mode", "install", "install: the guided installer; rescue: the \"Secours\" menu (read-only inventory, boot repair, reinstall)")
	saved := flag.String("saved-config", "", "rescue: a node configuration (answers as JSON) that pre-fills the reinstall questions; disks are never taken from it")
	journal := flag.String("journal", "/run/hearthrack-rescue.log", "rescue: where actions are journalled")
	flag.Parse()
	if *mode != "install" && *mode != "rescue" {
		log.Fatalf("installer: --mode %q: install or rescue", *mode)
	}

	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).Output()
	}
	src := installer.Source{Root: *root, Run: run}
	srv := &installer.Server{
		Token:    newToken(),
		Keymap:   loadKeys,
		Hardware: func(ctx context.Context) (installer.Hardware, error) { return installer.Detect(ctx, src) },
		Start: func(ctx context.Context, doc string) error {
			if err := writeAtomic(*out, []byte(doc)); err != nil {
				return err
			}
			if !*restart {
				return nil
			}
			// cloud-init of the live system must be done first (spike S0).
			_ = exec.CommandContext(ctx, "cloud-init", "status", "--wait").Run()
			return exec.CommandContext(ctx, "systemctl", "restart", "snap.subiquity.subiquity-server").Run()
		},
	}
	if *mode == "rescue" {
		runRescue(*consoleTTY, srv, run, *journal, *saved)
		return
	}
	ln, err := installer.ListenLoopback(*listen)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(os.Stderr, "installer: open http://%s/#%s\n", ln.Addr(), srv.Token)
	if *consoleTTY != "" {
		go runConsole(*consoleTTY, srv)
	}
	s := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute}
	log.Fatal(s.Serve(ln))
}

func newToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		log.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// writeAtomic writes 0600: the document is not secret, but nothing needs it
// readable by anyone else.
func writeAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".autoinstall-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// runConsole puts the text assistant on a terminal of its own, so it does not
// fight the installer's interface for tty1.
func runConsole(path string, srv *installer.Server) {
	tty, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		log.Printf("installer: text console %s: %v", path, err)
		return
	}
	defer func() { _ = tty.Close() }()
	// Switch the screen only now that the terminal is ours: a switch to a terminal
	// nothing serves would leave a black screen and hide the installer's own.
	if n, ok := strings.CutPrefix(path, "/dev/tty"); ok {
		_ = exec.Command("chvt", n).Run()
	}
	if err := installer.RunConsole(context.Background(), tty, tty, srv); err != nil {
		log.Printf("installer: text console: %v", err)
	}
}

// consoleKeymaps names, for each layout the installer offers, the keymap of the
// kbd package's loadkeys.
var consoleKeymaps = map[string]string{
	"us": "us", "fr": "fr", "be": "be-latin1", "gb": "uk", "de": "de", "es": "es", "it": "it",
}

// loadKeys switches the live console's keyboard layout.
func loadKeys(layout string) error {
	name, ok := consoleKeymaps[layout]
	if !ok {
		return fmt.Errorf("no console keymap for layout %q", layout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "loadkeys", name).CombinedOutput(); err != nil {
		return fmt.Errorf("loadkeys %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// runRescue serves the "Secours" menu on its terminal, and nothing else: no HTTP
// listener, no SSH, no write unless the person retypes a disk's serial.
func runRescue(path string, srv *installer.Server, run rescue.Runner, journal, saved string) {
	if path == "" {
		log.Fatal("installer: --mode rescue needs --console")
	}
	if saved != "" {
		a, err := loadSaved(saved)
		if err != nil {
			log.Fatalf("installer: --saved-config: %v", err)
		}
		srv.Defaults = a
	}
	tty, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		log.Fatalf("installer: rescue console %s: %v", path, err)
	}
	defer func() { _ = tty.Close() }()
	if n, ok := strings.CutPrefix(path, "/dev/tty"); ok {
		_ = exec.Command("chvt", n).Run()
	}
	env := rescue.Env{
		Hardware: srv.Hardware, Run: run, Journal: &rescue.Journal{Path: journal},
		ReportPath: rescue.ReportFile(),
		Reinstall:  func(ctx context.Context) error { return installer.RunConsole(ctx, tty, tty, srv) },
	}
	if err := rescue.RunMenu(context.Background(), tty, tty, env); err != nil {
		log.Printf("installer: rescue: %v", err)
	}
}

// loadSaved reads a saved node configuration strictly (unknown fields refused)
// and drops the disk choices: whatever the file says, the serial is retyped.
func loadSaved(path string) (installer.Answers, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return installer.Answers{}, err
	}
	var a installer.Answers
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, err
	}
	a.Disks = nil
	return a, nil
}
