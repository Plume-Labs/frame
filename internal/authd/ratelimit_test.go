package authd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Every request below reaches authd from the same peer, the console nginx, as
// in production: only X-Forwarded-For tells clients apart, so a limiter keyed
// on the peer would fail the per-client tests.
const nginxPeer = "10.0.0.5:41234"

// ingress is the proxy in front of nginx; nginx appends it to the chain.
const ingress = "10.0.0.9"

// noisy is the chain of the client every test exhausts.
const noisy = "198.51.100.7, " + ingress

func throttledServer(t *testing.T, burst int) *Server {
	t.Helper()
	srv := testServer(t)
	srv.limit = newClientLimiter(burst, time.Hour, 100, 1)
	return srv
}

func signInFrom(t *testing.T, srv *Server, path, xff string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.RemoteAddr = nginxPeer
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func exhaust(t *testing.T, srv *Server, burst int) {
	t.Helper()
	for i := range burst {
		if rec := signInFrom(t, srv, "/auth/login/begin", noisy); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d of the burst was throttled", i+1)
		}
	}
	rec := signInFrom(t, srv, "/auth/login/begin", noisy)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("request past the burst: status %d, want 429", rec.Code)
	}
	if s, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || s < 1 {
		t.Fatalf("Retry-After = %q, want a positive number of seconds", rec.Header().Get("Retry-After"))
	}
}

func TestOneNoisyClientDoesNotThrottleAnother(t *testing.T) {
	srv := throttledServer(t, 2)
	exhaust(t, srv, 2)

	if rec := signInFrom(t, srv, "/auth/login/begin", "198.51.100.8, "+ingress); rec.Code == http.StatusTooManyRequests {
		t.Fatal("a second client behind the same ingress and nginx was throttled by the first")
	}
}

// A client controls everything left of what the ingress appended: prepending
// forged addresses must neither reset its bucket nor reach another one.
func TestForgedForwardedForDoesNotEscapeTheThrottle(t *testing.T) {
	srv := throttledServer(t, 2)
	exhaust(t, srv, 2)

	for _, forged := range []string{"203.0.113.1", "198.51.100.8", "203.0.113.1, 203.0.113.2", "garbage"} {
		rec := signInFrom(t, srv, "/auth/login/begin", forged+", 198.51.100.7, "+ingress)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("forged X-Forwarded-For %q got status %d, want 429", forged, rec.Code)
		}
	}
}

// Every open tab renews its session on /auth/token: a throttled client must
// keep the sessions it already has.
func TestSessionRenewalIsNeverThrottled(t *testing.T) {
	srv := throttledServer(t, 1)
	exhaust(t, srv, 1)

	for range 5 {
		if rec := signInFrom(t, srv, "/auth/token", noisy); rec.Code == http.StatusTooManyRequests {
			t.Fatal("/auth/token was throttled")
		}
	}
}

func TestEverySignInRouteIsThrottled(t *testing.T) {
	for _, path := range []string{
		"/auth/bootstrap", "/auth/login/begin", "/auth/login/finish",
		"/auth/register/begin", "/auth/register/finish", "/auth/invite/accept",
	} {
		srv := throttledServer(t, 1)
		exhaust(t, srv, 1)
		if rec := signInFrom(t, srv, path, noisy); rec.Code != http.StatusTooManyRequests {
			t.Errorf("%s: status %d, want 429", path, rec.Code)
		}
	}
}

func keyOf(xff string, hops int) (string, bool) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = nginxPeer
	if xff != "" {
		for line := range strings.SplitSeq(xff, "\n") {
			req.Header.Add("X-Forwarded-For", line)
		}
	}
	return clientKey(req, hops)
}

func TestClientKey(t *testing.T) {
	for _, tc := range []struct {
		name, xff string
		same      string // another chain that must land in the same bucket
		other     string // and one that must not
	}{
		{name: "ipv6 hosts of one /64 share a bucket",
			xff: "2001:db8:1:2::1, " + ingress, same: "2001:db8:1:2:ffff::9, " + ingress, other: "2001:db8:1:3::1, " + ingress},
		{name: "a v4-mapped address is the v4 address",
			xff: "::ffff:198.51.100.7, " + ingress, same: noisy, other: "198.51.100.8, " + ingress},
		{name: "several header lines are one chain",
			xff: "203.0.113.1\n" + noisy, same: noisy, other: "203.0.113.1, " + ingress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, okA := keyOf(tc.xff, 1)
			b, okB := keyOf(tc.same, 1)
			c, okC := keyOf(tc.other, 1)
			if !okA || !okB || !okC {
				t.Fatalf("a complete chain yielded no key: %v %v %v", okA, okB, okC)
			}
			if a != b {
				t.Errorf("%q -> %q and %q -> %q, want one bucket", tc.xff, a, tc.same, b)
			}
			if a == c {
				t.Errorf("%q and %q both -> %q, want two buckets", tc.xff, tc.other, a)
			}
		})
	}
}

// Without the entry the hops promise, there is no address to trust: neither
// a client-written entry nor a shared one may become the key.
func TestUntrustworthyChainsYieldNoKey(t *testing.T) {
	for _, tc := range []struct {
		name, xff string
		hops      int
	}{
		{name: "missing header", xff: "", hops: 1},
		{name: "chain shorter than the hops", xff: noisy, hops: 2},
		{name: "only nginx's entry", xff: ingress, hops: 1},
		{name: "unparsable entry at the trusted depth", xff: "198.51.100.7, garbage, " + ingress, hops: 1},
	} {
		if key, ok := keyOf(tc.xff, tc.hops); ok {
			t.Errorf("%s: got key %q, want none", tc.name, key)
		}
	}
}

// Off unless ProxyHops says where the client address is.
func TestSignInIsNotThrottledByDefault(t *testing.T) {
	srv := testServer(t)
	for i := range signInBurst * 2 {
		if rec := signInFrom(t, srv, "/auth/login/begin", noisy); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d throttled with throttling off", i+1)
		}
	}
}

// A request whose chain is too short for the configured hops bypassed a proxy
// or met a misconfigured one: it is let through, never keyed on a shared or
// client-written address.
func TestShortChainIsNotThrottled(t *testing.T) {
	srv := testServer(t)
	srv.limit = newClientLimiter(1, time.Hour, 100, 2)
	for i := range 5 {
		if rec := signInFrom(t, srv, "/auth/login/begin", noisy); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d with a chain shorter than the hops was throttled", i+1)
		}
	}
}

// Many distinct addresses must neither grow the table past its cap nor be
// refused for being new.
func TestClientTableStaysBounded(t *testing.T) {
	l := newClientLimiter(2, time.Hour, 50, 0)
	now := time.Now()
	for i := range 1000 {
		if ok, _ := l.allow(fmt.Sprintf("198.51.%d.%d", i/256, i%256), now); !ok {
			t.Fatalf("address %d, never seen before, was throttled", i)
		}
		if len(l.clients) > 50 {
			t.Fatalf("table holds %d clients, cap is 50", len(l.clients))
		}
	}
}

func TestProxyHopsTurnsThrottlingOn(t *testing.T) {
	srv, err := NewServer(ServerConfig{ProxyHops: 1})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if srv.limit == nil || srv.limit.hops != 1 {
		t.Fatalf("ProxyHops 1 gave limiter %+v, want one reading 1 hop", srv.limit)
	}
}

func TestNegativeProxyHopsIsRefused(t *testing.T) {
	if _, err := NewServer(ServerConfig{ProxyHops: -1}); err == nil {
		t.Fatal("NewServer accepted a negative ProxyHops")
	}
}

// A full table forgets the clients whose bucket has refilled, and keeps the
// one still throttled: eviction must not hand a noisy client a fresh burst.
func TestFullTableForgetsIdleClientsNotThrottledOnes(t *testing.T) {
	l := newClientLimiter(1, time.Minute, 3, 0)
	start := time.Now()
	l.allow("198.51.100.1", start)
	l.allow("198.51.100.2", start)
	later := start.Add(30 * time.Second)
	l.allow("198.51.100.7", later)
	if ok, _ := l.allow("198.51.100.7", later); ok {
		t.Fatal("second call within the minute was allowed")
	}

	now := start.Add(65 * time.Second) // .1 and .2 have refilled, .7 has not
	if ok, _ := l.allow("198.51.100.9", now); !ok {
		t.Fatal("a new client was refused by a full table")
	}
	for _, idle := range []string{"198.51.100.1", "198.51.100.2"} {
		if _, kept := l.clients[idle]; kept {
			t.Errorf("idle client %s was kept", idle)
		}
	}
	if ok, _ := l.allow("198.51.100.7", now); ok {
		t.Fatal("eviction reset the throttled client's bucket")
	}
}
