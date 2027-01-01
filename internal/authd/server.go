package authd

import (
	"fmt"
	"net/http"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

const sessionCookie = "hearthrack_session"

// ServerConfig wires the HTTP surface to the pieces built in Tasks 3-7.
//
// Client and BootstrapSecretName exist only for /auth/bootstrap's two
// side effects that Store cannot perform on its own: Store is "authd's view
// of the HearthUser resources" (see store.go) and deliberately knows nothing
// about Secrets, so deleting the one-shot bootstrap Secret needs a raw
// client.Client rather than a new Store method. Creating the HearthUser itself
// does go through Store (a new Store.Create, alongside its existing
// AddCredential/UpdateSignCount/RemoveCredential) so every HearthUser write
// stays in one place.
type ServerConfig struct {
	Store  *Store
	Auth   *Authenticator
	Issuer *Issuer
	Codec  *ChallengeCodec

	// BootstrapSecret is the token value itself, compared constant-time
	// against what the caller presents.
	BootstrapSecret string
	// BootstrapSecretName is the Kubernetes Secret object deleted once
	// bootstrap succeeds, so the token cannot be replayed. Optional: if
	// empty (or Client is nil) the deletion step is skipped, which only
	// matters for tests that don't exercise bootstrap.
	BootstrapSecretName string
	// Client reaches the Kubernetes API directly for that Secret delete.
	Client client.Client

	Namespace  string
	TokenTTL   time.Duration
	SessionTTL time.Duration
	// ConsoleOrigin is the browser origin an invitation link points at, e.g.
	// "https://hearthrack.example". cmd/authd feeds it RP_ORIGIN — the value
	// WebAuthn already requires to be the console's exact origin — so this
	// adds no environment variable and cannot drift from the origin the
	// browser will actually be on.
	ConsoleOrigin string
	// InviteTTL bounds how long an invitation link is good for. Defaults to
	// 24 hours in NewServer.
	InviteTTL time.Duration
	// ProxyHops turns sign-in throttling on: how many proxies in front of the
	// console nginx append to X-Forwarded-For (1 for an ingress), which says
	// which entry is the client's address (see clientKey). 0, the default,
	// throttles nothing. Too low and users share a bucket; too high and a
	// client can pick its own.
	ProxyHops int
}

// Server is authd's HTTP surface: WebAuthn login, session cookies, OIDC
// discovery/JWKS, and the one-shot bootstrap.
//
// There is no password login. POST /auth/login/password existed, but nothing
// ever wrote status.passwordHash, and a password alone is a single factor on
// an admin console whose every other way in is a passkey. The route is not
// registered, so it answers the mux's own 404, byte for byte what any other
// absent path gets (TestPasswordLoginIsNotServed). Reopening it — and
// shipping the future "set a password" route — requires shipping a second
// factor (TOTP) with it in the same change.
type Server struct {
	cfg   ServerConfig
	mux   *http.ServeMux
	limit *clientLimiter
}

func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 12 * time.Hour
	}
	if cfg.InviteTTL == 0 {
		cfg.InviteTTL = 24 * time.Hour
	}
	if cfg.ProxyHops < 0 {
		return nil, fmt.Errorf("ProxyHops must not be negative, got %d", cfg.ProxyHops)
	}
	s := &Server{cfg: cfg, mux: http.NewServeMux()}
	if cfg.ProxyHops > 0 {
		s.limit = newClientLimiter(signInBurst, signInEvery, signInMaxClients, cfg.ProxyHops)
	}
	s.mux.HandleFunc("GET /.well-known/openid-configuration", s.handleDiscovery)
	s.mux.HandleFunc("GET /keys", s.handleJWKS)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	s.mux.HandleFunc("POST /auth/bootstrap", s.throttled(s.handleBootstrap))
	s.mux.HandleFunc("POST /auth/token", s.handleToken)
	s.mux.HandleFunc("POST /auth/logout", s.handleLogout)
	s.mux.HandleFunc("POST /auth/login/begin", s.throttled(s.handleLoginBegin))
	s.mux.HandleFunc("POST /auth/login/finish", s.throttled(s.handleLoginFinish))
	s.mux.HandleFunc("POST /auth/register/begin", s.throttled(s.handleRegisterBegin))
	s.mux.HandleFunc("POST /auth/register/finish", s.throttled(s.handleRegisterFinish))
	s.mux.HandleFunc("POST /auth/invite", s.handleInvite)
	s.mux.HandleFunc("POST /auth/invite/link", s.handleInviteLink)
	s.mux.HandleFunc("POST /auth/invite/accept", s.throttled(s.handleInviteAccept))
	s.mux.HandleFunc("POST /auth/enrol-link", s.throttled(s.handleEnrolLink))
	s.mux.HandleFunc("POST /auth/enrol-link/accept", s.throttled(s.handleEnrolLinkAccept))
	s.mux.HandleFunc("GET /auth/credentials", s.handleListCredentials)
	s.mux.HandleFunc("DELETE /auth/credentials/{id}", s.handleRevokeCredential)
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

func (s *Server) handleDiscovery(w http.ResponseWriter, _ *http.Request) {
	body, err := s.cfg.Issuer.Discovery()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (s *Server) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	body, err := s.cfg.Issuer.JWKS()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
