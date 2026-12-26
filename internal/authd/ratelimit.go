package authd

import (
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Sign-in throttling. A person signing in makes two calls (login begin and
// finish); twenty in a burst, then one every three seconds, is far above that
// and far below what guessing a bootstrap or invitation token needs.
const (
	signInBurst = 20
	signInEvery = 3 * time.Second
	// signInMaxClients bounds memory: one entry per client address.
	signInMaxClients = 10000
)

// clientLimiter throttles the anonymous sign-in routes per client address,
// and only when ServerConfig.ProxyHops says where that address is: off by
// default, because WebAuthn cannot be brute-forced and a limiter keyed on a
// shared address is worse than none. Never global: a global bucket, or one keyed on authd's peer (always the
// console nginx), would let one noisy caller lock every user out.
//
// shortcut: each authd replica counts on its own, so the effective limit is
// the replica count times the one above; move to a shared store only if that
// ever matters.
type clientLimiter struct {
	mu      sync.Mutex
	burst   int
	every   time.Duration
	max     int
	hops    int
	clients map[string]*clientBucket
}

type clientBucket struct {
	lim       *rate.Limiter
	throttled bool
}

func newClientLimiter(burst int, every time.Duration, maxClients, hops int) *clientLimiter {
	return &clientLimiter{burst: burst, every: every, max: maxClients, hops: hops, clients: map[string]*clientBucket{}}
}

// allow takes one token for key, or says how long until the next one.
func (l *clientLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.clients[key]
	if !ok {
		if len(l.clients) >= l.max {
			l.evict(now)
		}
		b = &clientBucket{lim: rate.NewLimiter(rate.Every(l.every), l.burst)}
		l.clients[key] = b
	}
	res := b.lim.ReserveN(now, 1)
	if d := res.DelayFrom(now); d > 0 {
		res.CancelAt(now)
		if !b.throttled && refusalLog.Allow() {
			slog.Warn("Throttled sign-in attempts", "client", key)
		}
		b.throttled = true
		return false, d
	}
	b.throttled = false
	return true, 0
}

// evict drops the clients whose bucket has refilled — forgetting them changes
// nothing. If every client is still mid-burst, the whole table is dropped:
// failing open for everyone beats refusing addresses never seen before, which
// would be the global lockout again.
func (l *clientLimiter) evict(now time.Time) {
	for k, b := range l.clients {
		if b.lim.TokensAt(now) >= float64(l.burst) {
			delete(l.clients, k)
		}
	}
	if len(l.clients) >= l.max {
		clear(l.clients)
	}
}

// clientKey is the address the request came from, as the hops authd trusts
// report it, and false when there is no such address to trust.
//
// The console nginx appends its own peer to X-Forwarded-For
// ($proxy_add_x_forwarded_for), and each of the hops proxies in front of it
// (the ingress) appends its peer in turn. Entry hops counted from the right is
// therefore what the outermost trusted proxy saw. Everything to its left was
// sent by the client and is never read, so prepending a forged address changes
// nothing. A chain too short to hold that entry, or an unparsable one, means a
// proxy did not do its part: the request is not limited, rather than keyed on
// a client-written entry or on a shared address that would lock everyone out.
//
// IPv6 is keyed on the /64: one host holds a whole /64 and could otherwise
// rotate through it, both past the limit and through the table.
func clientKey(r *http.Request, hops int) (string, bool) {
	chain := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	if len(chain) <= hops {
		return "", false
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(chain[len(chain)-1-hops]))
	if err != nil {
		return "", false
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		p, _ := ip.Prefix(64)
		return p.String(), true
	}
	return ip.String(), true
}

// throttled wraps an anonymous sign-in route. Not used on /auth/token, which
// every open tab calls to renew its session: throttling it would sign out
// people who are already in. A server without a limiter (ProxyHops 0) and a
// request without a trustworthy client address both pass through.
func (s *Server) throttled(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.limit != nil {
			if key, ok := clientKey(r, s.limit.hops); ok {
				if allowed, wait := s.limit.allow(key, time.Now()); !allowed {
					w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
					http.Error(w, "too many sign-in attempts, try again later", http.StatusTooManyRequests)
					return
				}
			}
		}
		h(w, r)
	}
}
