package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testKiosk(t *testing.T, onRestart func(*kiosk)) (*kiosk, *[]string) {
	t.Helper()
	var verbs []string
	k := newKiosk("unused.service", "http://127.0.0.1:8099/#secret")
	k.dir, k.wait = filepath.Join(t.TempDir(), "kiosk"), 50*time.Millisecond
	k.systemctl = func(verb string) error {
		verbs = append(verbs, verb)
		if verb == "restart" && onRestart != nil {
			onRestart(k)
		}
		return nil
	}
	return k, &verbs
}

func TestKioskThatNeverShowsThePageIsStopped(t *testing.T) {
	k, verbs := testKiosk(t, nil)
	k.pageLoaded() // the page being replaced: does not count for the new one
	k.show("")
	if !slices.Equal(*verbs, []string{"restart", "stop"}) {
		t.Errorf("systemctl calls: %v", *verbs)
	}
}

func TestKioskThatShowsThePageStaysWithTheChosenKeyboard(t *testing.T) {
	k, verbs := testKiosk(t, func(k *kiosk) { time.AfterFunc(5*time.Millisecond, k.pageLoaded) })
	k.wait = 10 * time.Second
	k.show("fr")
	if !slices.Equal(*verbs, []string{"restart"}) {
		t.Errorf("systemctl calls: %v", *verbs)
	}
	env, _ := os.ReadFile(filepath.Join(k.dir, "env"))
	if string(env) != "XKB_DEFAULT_LAYOUT=fr\n" {
		t.Errorf("env: %q", env)
	}
	page := filepath.Join(k.dir, "start.html")
	b, _ := os.ReadFile(page)
	fi, err := os.Stat(page)
	if err != nil || !strings.Contains(string(b), "#secret") || fi.Mode().Perm()&0o007 != 0 {
		t.Errorf("start page %q, %v, %v: the token must be there and readable by no other account", b, fi, err)
	}
}
