package authd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// mintEnrolLink has u's session ask for a link, with a body and a Host that
// try to name someone and somewhere else, and returns the token it carries.
func mintEnrolLink(t *testing.T, srv *Server, u *hearthrackv1beta1.HearthUser) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/enrol-link",
		strings.NewReader(`{"email":"bob@example.com","origin":"https://evil.example"}`))
	req.Host = "evil.example"
	req.AddCookie(sessionFor(t, srv, u))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("enrol-link = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if strings.Contains(body.URL, "?") || !strings.HasPrefix(body.URL, testConsoleOrigin+"/enrol#token=") {
		t.Fatalf("url = %q, want %s/enrol#token=… with nothing in the query string", body.URL, testConsoleOrigin)
	}
	return inviteURLToken(t, body.URL)
}

func acceptEnrolLink(t *testing.T, srv *Server, token string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, srv, http.MethodPost, "/auth/enrol-link/accept", `{"token":"`+token+`"}`)
}

func getAlice(t *testing.T, c client.Client) *hearthrackv1beta1.HearthUser {
	t.Helper()
	u, err := NewStore(c, "cluster-control").ByEmail(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatalf("ByEmail: %v", err)
	}
	return u
}

func TestEnrolLinkNeedsAFullSession(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleViewer, key("a", "laptop"))
	srv, _ := bootstrapServer(t, false, alice)
	if rec := do(t, srv, http.MethodPost, "/auth/enrol-link", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("enrol-link with no session = %d, want 401", rec.Code)
	}
	// The cookie an accepted link grants cannot mint a further link.
	enrol := sessionCookieFrom(t, acceptEnrolLink(t, srv, mintEnrolLink(t, srv, alice)))
	if rec := doWithCookie(t, srv, "/auth/enrol-link", "", enrol); rec.Code != http.StatusUnauthorized {
		t.Fatalf("enrol-link with an enrolment cookie = %d, want 401", rec.Code)
	}
}

// Any role may make a link, and only for its own account: the body naming
// bob is ignored.
func TestEnrolLinkIsForTheCallersOwnAccountOnly(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleViewer, key("a", "laptop"))
	bob := fixture("bob", "bob@example.com", hearthrackv1beta1.RoleAdmin, key("b", "laptop"))
	srv, _ := bootstrapServer(t, false, alice, bob)

	payload, err := testCodec().Open(PurposeEnrolLink, mintEnrolLink(t, srv, alice))
	if err != nil {
		t.Fatalf("the link does not open under PurposeEnrolLink: %v", err)
	}
	if _, email, ok := splitBound(payload); !ok || email != "alice@example.com" {
		t.Fatalf("link is for %q, want the caller's own account", email)
	}
}

func TestEnrolLinkGrantsAnEnrolmentWindowNeverASession(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, key("a", "laptop"))
	srv, _ := bootstrapServer(t, false, alice)
	token := mintEnrolLink(t, srv, alice)

	// The link token itself, presented as a session cookie.
	asCookie := &http.Cookie{Name: sessionCookie, Value: token}
	if rec := doWithCookie(t, srv, "/auth/token", "", asCookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("/auth/token with the link token as cookie = %d, want 401", rec.Code)
	}

	rec := acceptEnrolLink(t, srv, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("accept = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	// The holder is told whose account the key will join, before any ceremony.
	var accepted struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil || accepted.Email != "alice@example.com" {
		t.Fatalf("accept body = %q, want the account's address", rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	enrol := sessionCookieFrom(t, rec)
	if enrol.MaxAge != int(enrolSessionTTL.Seconds()) {
		t.Fatalf("enrolment cookie MaxAge = %d, want %d", enrol.MaxAge, int(enrolSessionTTL.Seconds()))
	}
	if rec := doWithCookie(t, srv, "/auth/register/begin", "", enrol); rec.Code != http.StatusOK {
		t.Fatalf("register/begin with the enrolment cookie = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/auth/token", "/auth/invite", "/auth/invite/link"} {
		if rec := doWithCookie(t, srv, path, `{"email":"x@example.com","role":"viewer"}`, enrol); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s with the enrolment cookie = %d, want 401", path, rec.Code)
		}
	}
	if rec := doWithCookieMethod(t, srv, http.MethodGet, "/auth/credentials", enrol); rec.Code != http.StatusUnauthorized {
		t.Fatalf("/auth/credentials with the enrolment cookie = %d, want 401", rec.Code)
	}
}

// Single-use without storage: once a key is enrolled, both the link and the
// cookie it granted are dead.
func TestEnrolLinkAndItsCookieDieOnceAKeyIsEnrolled(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleOperator, key("a", "laptop"))
	srv, c := bootstrapServer(t, false, alice)
	token := mintEnrolLink(t, srv, alice)
	enrol := sessionCookieFrom(t, acceptEnrolLink(t, srv, token))

	if err := NewStore(c, "cluster-control").AddCredential(context.Background(),
		getAlice(t, c), key("new", "phone")); err != nil {
		t.Fatalf("AddCredential: %v", err)
	}

	rec := acceptEnrolLink(t, srv, token)
	if rec.Code != http.StatusGone {
		t.Fatalf("accept after enrolment = %d, want 410", rec.Code)
	}
	if hasSessionCookie(rec) {
		t.Fatal("a spent link still handed out a cookie")
	}
	if rec := doWithCookie(t, srv, "/auth/register/begin", "", enrol); rec.Code != http.StatusUnauthorized {
		t.Fatalf("register/begin with a spent enrolment cookie = %d, want 401", rec.Code)
	}
}

// The version never goes back: enrolling a key through the link and revoking
// it again restores the key set, and must not revive the link or its cookie.
func TestEnrolLinkStaysDeadAfterTheEnrolledKeyIsRevoked(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleOperator, key("a", "laptop"))
	srv, c := bootstrapServer(t, false, alice)
	token := mintEnrolLink(t, srv, alice)
	enrol := sessionCookieFrom(t, acceptEnrolLink(t, srv, token))

	store := NewStore(c, "cluster-control")
	if err := store.AddCredential(context.Background(), getAlice(t, c), key("new", "phone")); err != nil {
		t.Fatalf("AddCredential: %v", err)
	}
	if err := store.RemoveCredential(context.Background(), getAlice(t, c), "new"); err != nil {
		t.Fatalf("RemoveCredential: %v", err)
	}
	if rec := acceptEnrolLink(t, srv, token); rec.Code != http.StatusGone || hasSessionCookie(rec) {
		t.Fatalf("accept after enrol+revoke = %d, want 410 and no cookie", rec.Code)
	}
	if rec := doWithCookie(t, srv, "/auth/register/begin", "", enrol); rec.Code != http.StatusUnauthorized {
		t.Fatalf("register/begin with the cookie after enrol+revoke = %d, want 401", rec.Code)
	}
}

// The enrolment cookie reaches register/finish too, not only begin: 400 means
// it was admitted and only the (garbage) ceremony failed.
func TestEnrolLinkCookieCanReachRegisterFinish(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleOperator, key("a", "laptop"))
	srv, _ := bootstrapServer(t, false, alice)
	enrol := sessionCookieFrom(t, acceptEnrolLink(t, srv, mintEnrolLink(t, srv, alice)))

	beginRec := doWithCookie(t, srv, "/auth/register/begin", "", enrol)
	var challenge *http.Cookie
	for _, c := range beginRec.Result().Cookies() {
		if c.Name == challengeCookie {
			challenge = c
		}
	}
	if challenge == nil {
		t.Fatalf("register/begin = %d and set no challenge cookie", beginRec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/register/finish", strings.NewReader("not-a-real-attestation"))
	req.AddCookie(enrol)
	req.AddCookie(challenge)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("register/finish with the enrolment cookie = %d, want 400 (admitted, ceremony failed)", rec.Code)
	}
}

func TestEnrolLinkAcceptPathRefusesADisabledAccount(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleOperator, key("a", "laptop"))
	srv, c := bootstrapServer(t, false, alice)
	token := mintEnrolLink(t, srv, alice)

	u := getAlice(t, c)
	u.Spec.State = hearthrackv1beta1.StateDisabled
	if err := c.Update(context.Background(), u); err != nil {
		t.Fatalf("disable: %v", err)
	}
	rec := acceptEnrolLink(t, srv, token)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("accept for a disabled account = %d, want 403", rec.Code)
	}
	if hasSessionCookie(rec) {
		t.Fatal("a disabled account was handed a cookie")
	}
	if rec := doWithCookie(t, srv, "/auth/enrol-link", "", sessionFor(t, srv, u)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("enrol-link from a disabled account = %d, want 401", rec.Code)
	}
}

func TestEnrolLinkAcceptRefusesExpiredForgedAndForeignTokens(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleOperator, key("a", "laptop"))
	srv, _ := bootstrapServer(t, false, alice)
	payload := append(accountVersionDigest(alice), "alice@example.com"...)

	expired, _ := testCodec().Seal(PurposeEnrolLink, payload, -time.Second)
	invite, _ := testCodec().Seal(PurposeInvite, []byte("alice@example.com"), time.Hour)
	session, _ := testCodec().Seal(PurposeSession, []byte("alice@example.com"), time.Hour)
	ghost, _ := testCodec().Seal(PurposeEnrolLink, append(accountVersionDigest(alice), "ghost@example.com"...), time.Hour)
	for name, token := range map[string]string{
		"forged": "forged.token", "expired": expired, "invite": invite, "session": session, "unknown": ghost,
	} {
		t.Run(name, func(t *testing.T) {
			rec := acceptEnrolLink(t, srv, token)
			if rec.Code != http.StatusUnauthorized || hasSessionCookie(rec) {
				t.Fatalf("accept with a %s token = %d (cookie %v), want 401 and no cookie", name, rec.Code, hasSessionCookie(rec))
			}
		})
	}

	// And the other way round: an enrolment link is not an invitation.
	link := mintEnrolLink(t, srv, alice)
	if rec := do(t, srv, http.MethodPost, "/auth/invite/accept", `{"token":"`+link+`"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("invite/accept with an enrolment link = %d, want 401", rec.Code)
	}
}

// A cross-site form posts text/plain without a preflight; neither accept
// route may answer it with a cookie.
func TestAcceptRoutesRefuseABodyThatIsNotJSON(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, key("a", "laptop"))
	srv, _ := bootstrapServer(t, false, alice)
	link := mintEnrolLink(t, srv, alice)
	invite := inviteBob(t, srv, alice)
	for path, token := range map[string]string{"/auth/enrol-link/accept": link, "/auth/invite/accept": invite} {
		for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x", ""} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"token":"`+token+`"}`))
			if ct != "" {
				req.Header.Set("Content-Type", ct)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnsupportedMediaType || hasSessionCookie(rec) {
				t.Fatalf("%s with Content-Type %q = %d (cookie %v), want 415 and no cookie", path, ct, rec.Code, hasSessionCookie(rec))
			}
		}
	}
}

// Two ceremonies finishing at once on one enrolment-link cookie both pass
// sessionUserFor before either writes. The write is pinned to the version
// that was read, so the one holding a stale object is refused, not retried.
func TestPinnedCredentialWriteRefusesAStaleObject(t *testing.T) {
	store := storeWith(t, fixture("alice", "alice@example.com", hearthrackv1beta1.RoleOperator, key("a", "laptop")))
	ctx := context.Background()
	first, _ := store.ByEmail(ctx, "alice@example.com")
	second, _ := store.ByEmail(ctx, "alice@example.com")

	if err := store.AddCredentialAt(ctx, first, key("one", "phone")); err != nil {
		t.Fatalf("first pinned write: %v", err)
	}
	if err := store.AddCredentialAt(ctx, second, key("two", "tablet")); !apierrors.IsConflict(err) {
		t.Fatalf("second pinned write on a stale object = %v, want a conflict", err)
	}
	now, _ := store.ByEmail(ctx, "alice@example.com")
	if n := len(now.Status.Credentials); n != 2 {
		t.Fatalf("credentials = %d, want 2 (the original and one enrolled through the cookie)", n)
	}
}

// handleRegisterFinish pins the write for an enrolment-link cookie, and only
// for it: an ordinary session keeps the retrying write.
func TestRegisterFinishPinsTheWriteOnlyForAnEnrolmentLinkCookie(t *testing.T) {
	alice := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleOperator, key("a", "laptop"))
	srv, _ := bootstrapServer(t, false, alice)
	var pinned []bool
	orig := finishRegistration
	t.Cleanup(func() { finishRegistration = orig })
	finishRegistration = func(_ *Authenticator, _ context.Context, _ *hearthrackv1beta1.HearthUser, _ string, _ []byte, _ string, p bool) error {
		pinned = append(pinned, p)
		return nil
	}
	finish := func(cookie *http.Cookie) {
		req := httptest.NewRequest(http.MethodPost, "/auth/register/finish", strings.NewReader("{}"))
		req.AddCookie(cookie)
		req.AddCookie(&http.Cookie{Name: challengeCookie, Value: "x"})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("register/finish = %d, want 204", rec.Code)
		}
	}
	finish(sessionCookieFrom(t, acceptEnrolLink(t, srv, mintEnrolLink(t, srv, alice))))
	finish(sessionFor(t, srv, alice))
	if len(pinned) != 2 || !pinned[0] || pinned[1] {
		t.Fatalf("pinned = %v, want [true false]", pinned)
	}
}
