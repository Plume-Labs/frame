package authd

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"time"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// enrolLinkTTL bounds an enrolment link: long enough to open it in another
// browser, short enough that a copy left in a chat is dead by the time anyone
// finds it.
const enrolLinkTTL = 10 * time.Minute

// accountVersionDigest names one exact version of u: its uid and its
// resourceVersion. An enrolment link and the cookie it grants both carry it,
// and both are refused once it changes, which is what makes them single-use
// without any stored state. The version never goes back: a digest of the key
// set did, since enrolling a key and revoking it again restored it and revived
// the link. Fails closed: any other write to the account in the meantime (a
// role change, a sign-in elsewhere that advances a sign counter) also voids
// the link, and the user makes another. The uid keeps an account deleted and
// re-created under the same address from matching.
func accountVersionDigest(u *hearthrackv1beta1.HearthUser) []byte {
	h := sha256.New()
	h.Write([]byte(u.UID))
	h.Write([]byte{0})
	h.Write([]byte(u.ResourceVersion))
	return h.Sum(nil)
}

// sealBound seals digest||email under purpose. The digest has a fixed length,
// so splitting it back off needs no separator.
func (s *Server) sealBound(purpose Purpose, u *hearthrackv1beta1.HearthUser, ttl time.Duration) (string, error) {
	return s.cfg.Codec.Seal(purpose, append(accountVersionDigest(u), u.Spec.Email...), ttl)
}

// splitBound undoes sealBound's payload layout.
func splitBound(payload []byte) (digest []byte, email string, ok bool) {
	if len(payload) <= sha256.Size {
		return nil, "", false
	}
	return payload[:sha256.Size], string(payload[sha256.Size:]), true
}

// handleEnrolLink lets a signed-in user, of any role, enrol one more key for
// their own account from another browser — typically on the console's new
// address after RP_ORIGIN moved, where the keys they already hold no longer
// work.
//
// The account is the caller's own, by construction: nothing is read from the
// body or the query. The link is built from ConsoleOrigin, which is RP_ORIGIN,
// so it always points where WebAuthn will accept the new key — including when
// the caller is still on the old address in a tab whose session outlived the
// move. Nothing the caller sends about a host is needed or trusted.
//
// What a stolen session gains here is nothing it lacked: a session can already
// enrol a key directly through register/begin and register/finish. The link
// is the same power, narrower (one key, ten minutes) and portable to another
// browser. CSRF is closed the same way as every other POST here: the session
// cookie is SameSite=Strict, and the response is JSON a cross-site page
// cannot read.
//
// Strict sessionUser: an enrolment cookie cannot mint a further link.
func (s *Server) handleEnrolLink(w http.ResponseWriter, r *http.Request) {
	u, ok := s.sessionUser(w, r)
	if !ok {
		return
	}
	sealed, err := s.sealBound(PurposeEnrolLink, u, enrolLinkTTL)
	if err != nil {
		slog.Error("enrol link: failed to seal the token", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Audit line. The role, never the address or the token: no authd log line
	// carries an account (see handleLoginFinish).
	slog.Info("Created enrolment link", "role", u.Spec.Role, "keys", len(u.Status.Credentials))
	w.Header().Set("Content-Type", "application/json")
	// A bearer credential in a body; see handleInvite.
	w.Header().Set("Cache-Control", "no-store")
	// Fragment, never query string, with QueryEscape: see handleInvite.
	_ = json.NewEncoder(w).Encode(map[string]any{
		"url": s.cfg.ConsoleOrigin + "/enrol#token=" + url.QueryEscape(sealed),
	})
}

// requireJSON refuses, with 415 and before anything else, a body not declared
// as application/json. The two accept routes are anonymous and set
// hearthrack_session: a cross-site HTML form can POST text/plain without a CORS
// preflight, and SameSite does not stop a response from setting a cookie, so
// without this any page could overwrite a visitor's session with an
// enrolment cookie for an account of the attacker's choosing. A form cannot
// send application/json; a script on another origin can only after a
// preflight nothing here answers.
func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		http.Error(w, "the body must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

// handleEnrolLinkAccept spends an enrolment link: it grants a PurposeEnrolKey
// cookie, which reaches only register/begin and register/finish, never a
// session (see sessionUserFor).
//
// Every refusal that does not prove the holder has a valid link for this exact
// account answers the same 401, as handleInviteAccept does, so the route is no
// account-enumeration oracle.
//
// On success it answers the account's address to the holder, so the page can
// say whose account the key will join before any ceremony: a link someone
// else made enrols a key into *their* account. That tells the holder nothing
// the token does not already carry — it is signed, not encrypted.
func (s *Server) handleEnrolLinkAccept(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	const invalid = "this link is invalid or has expired"
	payload, err := s.cfg.Codec.Open(PurposeEnrolLink, body.Token)
	if err != nil {
		logRefusal("enrol link: token", err)
		http.Error(w, invalid, http.StatusUnauthorized)
		return
	}
	digest, email, ok := splitBound(payload)
	if !ok {
		http.Error(w, invalid, http.StatusUnauthorized)
		return
	}
	u, err := s.cfg.Store.ByEmail(r.Context(), email)
	if err != nil {
		logRefusal("enrol link: account lookup", err)
		http.Error(w, invalid, http.StatusUnauthorized)
		return
	}
	// Another identity-issuing path; see requireIssuable. 403 for the reason
	// handleInviteAccept gives.
	if err := requireIssuable(u); err != nil {
		http.Error(w, "this account is disabled", http.StatusForbidden)
		return
	}
	if !bytes.Equal(digest, accountVersionDigest(u)) {
		http.Error(w, "this link has already been used, or the account changed since it was created: make a new one",
			http.StatusGone)
		return
	}
	cookie, err := s.sealBound(PurposeEnrolKey, u, enrolSessionTTL)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.setSessionCookie(w, cookie, enrolSessionTTL)
	slog.Info("Accepted enrolment link", "role", u.Spec.Role)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"email": u.Spec.Email})
}
