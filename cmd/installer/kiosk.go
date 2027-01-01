package main

import (
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

const (
	kioskDir = "/run/hearthrack-kiosk" // shared with hack/kiosk/*.service
	kioskGID = 59990                   // the kiosk's own account (hack/kiosk/Containerfile)
	// A browser read from a slow USB key takes a while; a screen that shows nothing must not last.
	kioskWait = 2 * time.Minute
)

// kiosk shows the page on the machine's own screen. A kiosk that does not load
// the page in time is stopped, and its unit gives the screen back to the text
// assistant.
type kiosk struct {
	dir, url  string
	wait      time.Duration
	systemctl func(verb string) error
	loaded    chan struct{}
	mu        sync.Mutex // one show at a time
}

func newKiosk(unit, url string) *kiosk {
	return &kiosk{
		dir: kioskDir, url: url, wait: kioskWait, loaded: make(chan struct{}, 1),
		systemctl: func(verb string) error { return exec.Command("systemctl", verb, unit).Run() },
	}
}

func (k *kiosk) pageLoaded() {
	select {
	case k.loaded <- struct{}{}:
	default:
	}
}

// show (re)starts the kiosk with a keyboard layout ("" is the default one).
func (k *kiosk) show(layout string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.configure(layout); err != nil {
		log.Printf("installer: kiosk: %v; the text assistant stays on the screen", err)
		return
	}
	if err := k.systemctl("restart"); err != nil {
		log.Printf("installer: kiosk did not start: %v", err)
	}
	// Emptied only now: until the restart, the page being replaced can still load.
	select {
	case <-k.loaded:
	default:
	}
	select {
	case <-k.loaded:
	case <-time.After(k.wait):
		log.Printf("installer: the kiosk did not show the page within %s; back to the text assistant", k.wait)
		if err := k.systemctl("stop"); err != nil {
			log.Printf("installer: stopping the kiosk: %v", err)
		}
	}
}

// configure writes what the kiosk reads at its start. The address carries the
// token, so it goes in a page only the kiosk's account can read, never on a
// command line.
func (k *kiosk) configure(layout string) error {
	if err := os.MkdirAll(k.dir, 0o750); err != nil {
		return err
	}
	url, err := json.Marshal(k.url) // a JavaScript string too
	if err != nil {
		return err
	}
	page := "<!doctype html><meta charset=utf-8><script>location.replace(" + string(url) + ")</script>\n"
	env := ""
	if layout != "" {
		env = "XKB_DEFAULT_LAYOUT=" + layout + "\n"
	}
	for name, b := range map[string][]byte{"start.html": []byte(page), "env": []byte(env)} {
		if err := os.WriteFile(filepath.Join(k.dir, name), b, 0o640); err != nil {
			return err
		}
	}
	if os.Geteuid() != 0 {
		return nil // a dry run, or a test
	}
	for _, p := range []string{k.dir, filepath.Join(k.dir, "start.html")} {
		if err := os.Chown(p, 0, kioskGID); err != nil {
			return err
		}
	}
	return nil
}
