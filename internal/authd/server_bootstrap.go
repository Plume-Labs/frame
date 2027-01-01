package authd

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// emailPattern mirrors the CRD's own validation
// (`+kubebuilder:validation:Pattern` on HearthUserSpec.Email in
// api/hearthrack/v1beta1/hearthuser_types.go): no '@' or whitespace on either side of
// exactly one '@'. Checking it here means a malformed email is rejected with
// a clean 400 instead of surfacing as an opaque admission-webhook failure
// after the Secret has already been consulted.
var emailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)

// handleBootstrap creates the very first HearthUser, as an admin, then deletes
// the one-shot Secret that authorized it.
//
// Two independent locks close this door, deliberately: AdminCount() > 0
// refuses the request before the token is even checked, and — once that
// first admin exists — the Secret is gone too, so a second replica racing on
// a stale Secret still can't use it. Neither lock alone is enough: the count
// check is what makes a second call 404 instead of leaking whether a stale
// token is "merely" wrong; the Secret delete is what makes the token itself
// worthless afterward, independent of the HearthUser being deleted, edited or
// never created (Store.Create failing halfway through the request would
// otherwise leave a permanently valid token around, e.g. after a rollback).
func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	if n, err := s.cfg.Store.AdminCount(r.Context()); err != nil || n > 0 {
		http.NotFound(w, r)
		return
	}
	// An empty BootstrapSecret means no token is configured — either it was
	// never set, or (the designed steady state) it was already consumed and
	// the Secret deleted. This must be checked before the compare below:
	// subtle.ConstantTimeCompare returns 1 for two empty slices, so without
	// this a request with no "token" field at all (body.Token == "") would
	// match an empty s.cfg.BootstrapSecret and mint an unauthenticated admin.
	if s.cfg.BootstrapSecret == "" {
		http.NotFound(w, r)
		return
	}

	var body struct {
		Token string `json:"token"`
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Token), []byte(s.cfg.BootstrapSecret)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Length as well as shape, the same pair handleInvite checks
	// (server_invite.go). emailPattern alone matches a local part of any
	// length, so without maxEmailLength here the same address that gets a
	// clean 400 from /auth/invite gets a 204-then-nothing from this route —
	// the create fails at admission against the CRD's own MaxLength on
	// spec.email, and surfaces as an opaque 500 after the bootstrap Secret
	// has already been consulted. One rule, one answer, both doors.
	if !emailPattern.MatchString(body.Email) || len(body.Email) > maxEmailLength {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	name := hearthUserNameForEmail(body.Email)
	if name == "" {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	user := &hearthrackv1beta1.HearthUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.cfg.Namespace},
		Spec: hearthrackv1beta1.HearthUserSpec{
			Email: body.Email,
			Role:  hearthrackv1beta1.RoleAdmin,
			// The first admin enrols a passkey next (POST /auth/register/*,
			// once they have a session); it does not get a password by
			// default.
			PasswordAuth: hearthrackv1beta1.PasswordDisabled,
		},
	}
	if err := s.cfg.Store.Create(r.Context(), user); err != nil {
		// Never log the token; this is a Kubernetes API error about the
		// HearthUser object, not the request body.
		slog.Error("bootstrap: failed to create the first admin", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	s.deleteBootstrapSecret(r)

	// Leave the caller holding a session, not just a created account: the
	// only way to enrol a passkey is POST /auth/register/begin, which reads
	// the account off the session cookie (see handleRegisterBegin), and by
	// the time this handler returns the token that got the caller here is
	// already spent — AdminCount() > 0 now closes /auth/bootstrap for good.
	// Returning 204 without a session would leave the freshly-created admin
	// unreachable: no password (authd serves no password login), no credential yet,
	// and no way back in short of hand-editing the HearthUser's status or
	// deleting the ValidatingWebhookConfiguration that guards the last
	// admin.
	if !s.setSession(w, user) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteBootstrapSecret is best-effort on purpose: the HearthUser already
// exists by the time this runs, and the AdminCount guard above closes
// /auth/bootstrap regardless of whether this delete succeeds. A failure here
// is logged for an operator to clean up by hand, not returned as a request
// failure — the caller already got the admin account it asked for.
func (s *Server) deleteBootstrapSecret(r *http.Request) {
	if s.cfg.Client == nil || s.cfg.BootstrapSecretName == "" {
		return
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: s.cfg.BootstrapSecretName, Namespace: s.cfg.Namespace},
	}
	// context.WithoutCancel, not r.Context(): net/http cancels the request
	// context the instant the client connection closes, and this delete is
	// the durable half of the two-lock close described above (Store.Create
	// already happened by the time this runs). A caller that hangs up right
	// after receiving — or even before receiving — the response must not be
	// able to skip the Secret delete just by disconnecting early.
	ctx := context.WithoutCancel(r.Context())
	if err := s.cfg.Client.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
		slog.Error("bootstrap: failed to delete the bootstrap secret; delete it manually so the token cannot be reused",
			"secret", s.cfg.BootstrapSecretName, "namespace", s.cfg.Namespace, "error", err)
	}
}

// hearthUserNameForEmail derives a deterministic, valid Kubernetes object name
// from an email address. An email is not a legal object name (RFC 1123
// subdomain: lowercase alphanumerics, '-' and '.', starting/ending
// alphanumeric) — most obviously because of the '@' — so this lowercases the
// address, spells out the '@' as "-at-", and replaces every other disallowed
// character with '-'.
//
// That sanitization alone is not collision-resistant: "bob+ops@example.com"
// and "bob-ops@example.com" sanitize to the same string, and truncation at
// the Kubernetes name length limit creates a second collision class. This
// function now has two callers — the bootstrap handler (runs once, before
// any account exists) and the invite handler (runs whenever an admin asks) —
// so a collision is no longer a one-time, self-inflicted accident; it is a
// live possibility every time an account is created. A short hash suffix
// (first 8 hex characters of sha256 of the lowercased address) is appended
// to make two distinct addresses derive distinct names regardless of what
// sanitization does to their readable prefix. This does not replace an
// email-uniqueness check — see the invite route's own case-insensitive
// lookup — it only keeps the *name* collision-free once uniqueness has
// already been established by email.
func hearthUserNameForEmail(email string) string {
	lower := strings.ToLower(email)
	spelled := strings.ReplaceAll(lower, "@", "-at-")

	var b strings.Builder
	for _, r := range spelled {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	base := strings.Trim(b.String(), "-.")
	if base == "" {
		return ""
	}

	sum := sha256.Sum256([]byte(lower))
	suffix := "-" + hex.EncodeToString(sum[:])[:8]

	// 64, not RFC 1123's 253, because the name is used verbatim as the
	// WebAuthn user handle: webauthnUser.WebAuthnID() (webauthn.go) returns
	// []byte(u.Name), and WebAuthn Level 2 caps user.id at 64 bytes. Browsers
	// enforce that cap; go-webauthn does not check it. So an over-long name
	// is not an error anywhere in Go — it is a TypeError out of
	// navigator.credentials.create(), landing in the acceptance page's error
	// banner with nothing the invitee can act on.
	//
	// The arithmetic is what makes 253 the wrong bound: "@" is spelled
	// "-at-" (+3) and the hash suffix is "-" plus 8 hex characters (+9), so
	// any address over 52 characters used to derive a handle past the cap —
	// well inside what RFC 5321 allows and what the invite route accepts
	// (maxEmailLength, 254). 253 remains the outer bound a Kubernetes object
	// name must satisfy; 64 is the tighter one that now governs, and
	// satisfying it satisfies both.
	//
	// The readable prefix is what gets cut, never the suffix: that hash is
	// the entire reason two distinct addresses cannot derive one name, and
	// trimming the tail instead would reintroduce the collision precisely
	// where it is most likely — long addresses, whose shared readable
	// prefixes are what survive truncation.
	//
	// base was already Trim-ed above, so it starts and ends alphanumeric;
	// truncating it can only shorten it, never empty it, so there is no
	// second "base == ''" case to guard here. Slicing by byte is safe because
	// the loop above emits only ASCII — every rune outside [a-z0-9-.] became
	// '-' — so no multi-byte character can be cut in half.
	const maxNameLength = 64
	if len(base)+len(suffix) > maxNameLength {
		base = strings.TrimRight(base[:maxNameLength-len(suffix)], "-.")
	}
	return base + suffix
}
