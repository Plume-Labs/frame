package provision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxBaseImageBytes bounds the download: generous for the server ISO (the
// pinned one is 4,080,486,400 bytes, 95 % of the previous 4 GiB cap -- the
// next point release would have been refused), and finite. Without it an unbounded io.Copy runs to
// completion, or to disk exhaustion, before the checksum it's all in aid of
// is ever checked.
//
// A var, not a const, solely so a test can shrink it and prove the cap
// actually truncates a download, without needing a multi-gigabyte fixture.
var maxBaseImageBytes int64 = 6 << 30 // 6 GiB

type BaseSource struct {
	URL    string
	SHA256 string
}

// schemeHTTPS is the URL scheme of a TLS-protected download.
const schemeHTTPS = "https"

// DefaultBase is the image this lot is built against. The checksum is the
// integrity control, verified against Ubuntu's published SHA256SUMS
// (https://releases.ubuntu.com/24.04/SHA256SUMS) on 2026-09-29; changing
// either field is a deliberate act.
func DefaultBase() BaseSource {
	return BaseSource{
		URL:    "https://releases.ubuntu.com/24.04/ubuntu-24.04.5-live-server-amd64.iso",
		SHA256: "97f3d7ffb032c3eb3b23d2c8be9cc76e60c2c1f2c0146ba5ba9fe01cafae0fd8",
	}
}

// baseHTTPClient is http.DefaultClient's behaviour plus one refusal: a
// download that starts on https is not followed onto http. The checksum
// would still catch different bytes, but the https a caller asked for
// (cmd/bootstrap's HEARTHRACK_BASE_ISO_URL requires it) should hold for the
// whole transfer, not only its first request. A var so a test can give it
// a transport that trusts an httptest TLS server.
var baseHTTPClient = &http.Client{
	CheckRedirect: refuseHTTPSDowngrade,
	// Connection and header timeouts only: the body is an ISO of a few GiB, so
	// no overall deadline. The caller's ctx bounds the whole transfer.
	Transport: boundedTransport(time.Minute),
}

func refuseHTTPSDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if via[0].URL.Scheme == schemeHTTPS && req.URL.Scheme != schemeHTTPS {
		return fmt.Errorf("refusing a redirect from https to %s://%s", req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// FetchBase returns the path to a verified copy of src inside dir.
//
// A file that fails its checksum is removed rather than left in place: on the
// next run a leftover is indistinguishable from a cache hit, which turns one
// bad download into a permanently poisoned cache.
func FetchBase(ctx context.Context, dir string, src BaseSource) (string, error) {
	base := filepath.Base(src.URL)
	if !validPathComponent(base) {
		return "", fmt.Errorf("BaseSource.URL %q: base name %q is not a plain filename", src.URL, base)
	}
	path := filepath.Join(dir, base)

	if got, err := fileSHA256(path); err == nil && got == src.SHA256 {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := baseHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch %s: HTTP %d", src.URL, resp.StatusCode)
	}

	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxBaseImageBytes))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("fetch %s: %w", src.URL, firstErr(copyErr, closeErr))
	}

	if got := hex.EncodeToString(h.Sum(nil)); got != src.SHA256 {
		_ = os.Remove(path)
		return "", fmt.Errorf("fetch %s: sha256 %s, want %s", src.URL, got, src.SHA256)
	}
	return path, nil
}

// validPathComponent refuses a base name that isn't a single plain path
// element -- "..", ".", empty, or anything carrying a separator. filepath.Base
// on a crafted URL like "https://host/foo/.." yields "..", and joining that
// under dir would write outside it.
func validPathComponent(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsRune(name, filepath.Separator)
}

// firstErr, not cmp: cmp is a standard library package name, and shadowing it
// in a file that may later want cmp.Or is a trap for whoever writes that line.
func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
