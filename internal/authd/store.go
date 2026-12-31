package authd

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// ErrUserNotFound is returned for both an unknown email and an unknown
// credential, so a caller cannot use the error to tell which addresses exist.
var ErrUserNotFound = errors.New("no such user")

// ErrLastCredential is the refusal to strip an account of its last way in. It
// is a distinct error so an HTTP caller can tell a deliberate refusal (409)
// from an apiserver failure (500) without matching on message text.
var ErrLastCredential = errors.New("refusing to remove an account's last credential")

// errNoChange is returned by a mutateStatus callback that has nothing to write.
var errNoChange = errors.New("no change")

// Store is authd's view of the HearthUser resources.
type Store struct {
	client    client.Client
	namespace string
}

func NewStore(c client.Client, namespace string) *Store {
	return &Store{client: c, namespace: namespace}
}

func (s *Store) list(ctx context.Context) ([]hearthrackv1beta1.HearthUser, error) {
	var users hearthrackv1beta1.HearthUserList
	if err := s.client.List(ctx, &users, client.InNamespace(s.namespace)); err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}
	return users.Items, nil
}

// ByEmail resolves an identity from a caller-supplied address by exact
// match. Every caller of this method is answering "which account holds the
// credential/session that was just verified" (sessionUser),
// not "does an account claiming this address already exist" — an
// identity-resolution lookup must return the one account the caller actually
// authenticated as, never whichever case-variant happens to sort first in
// the list. Folding case here would let "bob@example.com" and
// "Bob@Example.com" — two distinct accounts, if such a pair ever exists —
// resolve to each other depending on object-name ordering, independent of
// which one the caller's credential actually belongs to. A duplicate-address
// check is a different question, answered separately where it's asked (see
// the invite route's own case-insensitive lookup).
func (s *Store) ByEmail(ctx context.Context, email string) (*hearthrackv1beta1.HearthUser, error) {
	items, err := s.list(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Spec.Email == email {
			return &items[i], nil
		}
	}
	return nil, ErrUserNotFound
}

// Create writes a brand-new HearthUser. Two callers reach it: /auth/bootstrap
// for the first admin, and /auth/invite for everyone after. Every other write
// in this package goes through Status().Update via
// AddCredential/UpdateSignCount/RemoveCredential, because every other write
// is authd editing an account that already exists.
func (s *Store) Create(ctx context.Context, u *hearthrackv1beta1.HearthUser) error {
	if u.Namespace == "" {
		u.Namespace = s.namespace
	}
	if err := s.client.Create(ctx, u); err != nil {
		return fmt.Errorf("creating user: %w", err)
	}
	return nil
}

// ByCredentialID resolves the account owning a credential, which is how the
// usernameless sign-in flow identifies who is at the keyboard.
func (s *Store) ByCredentialID(ctx context.Context, credID string) (*hearthrackv1beta1.HearthUser, error) {
	items, err := s.list(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		for _, c := range items[i].Status.Credentials {
			if c.ID == credID {
				return &items[i], nil
			}
		}
	}
	return nil, ErrUserNotFound
}

func (s *Store) AdminCount(ctx context.Context) (int, error) {
	items, err := s.list(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range items {
		if u.Spec.Role == hearthrackv1beta1.RoleAdmin {
			n++
		}
	}
	return n, nil
}

// mutateStatus applies fn to the freshest copy of u and writes its status,
// retrying on a resourceVersion conflict.
//
// authd is the only writer of status.credentials, but it is not a single
// writer: two requests for the same account (a login bumping the sign
// counter while the user enrols a second key) read the same resourceVersion,
// and the loser of a plain Update failed with a conflict that surfaced as a
// failed login or a failed enrolment. fn runs again against the refreshed
// object on every attempt, so its guards (duplicate credential, last
// credential) judge the state that is actually stored, not the one this
// request read earlier. On success u is replaced by what was written.
func (s *Store) mutateStatus(
	ctx context.Context, u *hearthrackv1beta1.HearthUser, fn func(*hearthrackv1beta1.HearthUser) error,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var fresh hearthrackv1beta1.HearthUser
		if err := s.client.Get(ctx, client.ObjectKeyFromObject(u), &fresh); err != nil {
			return err
		}
		if err := fn(&fresh); err != nil {
			if errors.Is(err, errNoChange) {
				fresh.DeepCopyInto(u)
				return nil
			}
			return err
		}
		if err := s.client.Status().Update(ctx, &fresh); err != nil {
			return err
		}
		fresh.DeepCopyInto(u)
		return nil
	})
}

// AddCredentialAt adds cred only if u is still exactly the stored version:
// no refetch and no retry, so a conflict is returned as a refusal. It is the
// write behind an enrolment-link cookie, which is bound to one version of the
// account: two ceremonies finishing at once on the same cookie both passed
// sessionUserFor's check, and with AddCredential's retry both would land.
func (s *Store) AddCredentialAt(ctx context.Context, u *hearthrackv1beta1.HearthUser, cred hearthrackv1beta1.WebAuthnCredential) error {
	f := u.DeepCopy()
	for _, existing := range f.Status.Credentials {
		if existing.ID == cred.ID {
			return fmt.Errorf("credential %s is already enrolled", cred.ID)
		}
	}
	f.Status.Credentials = append(f.Status.Credentials, cred)
	if err := s.client.Status().Update(ctx, f); err != nil {
		return err
	}
	f.DeepCopyInto(u)
	return nil
}

func (s *Store) AddCredential(ctx context.Context, u *hearthrackv1beta1.HearthUser, cred hearthrackv1beta1.WebAuthnCredential) error {
	return s.mutateStatus(ctx, u, func(f *hearthrackv1beta1.HearthUser) error {
		for _, existing := range f.Status.Credentials {
			if existing.ID == cred.ID {
				return fmt.Errorf("credential %s is already enrolled", cred.ID)
			}
		}
		f.Status.Credentials = append(f.Status.Credentials, cred)
		return nil
	})
}

// UpdateSignCount records the authenticator's counter. It never lowers a stored
// counter: a concurrent login may already have stored a higher one, and
// lowering it would blunt cloned-authenticator detection.
func (s *Store) UpdateSignCount(ctx context.Context, u *hearthrackv1beta1.HearthUser, credID string, count uint32) error {
	return s.mutateStatus(ctx, u, func(f *hearthrackv1beta1.HearthUser) error {
		for i := range f.Status.Credentials {
			if f.Status.Credentials[i].ID == credID {
				if count <= f.Status.Credentials[i].SignCount {
					// Nothing to write (synced passkeys report 0 forever): skip
					// the apiserver round trip. errNoChange is swallowed below.
					return errNoChange
				}
				f.Status.Credentials[i].SignCount = count
				return nil
			}
		}
		return ErrUserNotFound
	})
}

// RemoveCredential refuses to strip an account of its last way in.
//
// Same class of guard as the admission webhook's, applied here because authd
// is the only writer of status.credentials: revoking the final key would lock
// its owner out with no recovery short of kubectl.
//
// Every account's last way in is a passkey, whatever spec.passwordAuth says:
// authd serves no password login (see Server), so a password is not a
// fallback and spec.passwordAuth: enabled no longer loosens this guard. It
// did while POST /auth/login/password existed; keeping that exemption after
// closing the route would let an account with passwordAuth: enabled revoke
// its only key and strand itself.
func (s *Store) RemoveCredential(ctx context.Context, u *hearthrackv1beta1.HearthUser, credID string) error {
	return s.mutateStatus(ctx, u, func(f *hearthrackv1beta1.HearthUser) error {
		kept := make([]hearthrackv1beta1.WebAuthnCredential, 0, len(f.Status.Credentials))
		found := false
		for _, c := range f.Status.Credentials {
			if c.ID == credID {
				found = true
				continue
			}
			kept = append(kept, c)
		}
		if !found {
			return ErrUserNotFound
		}
		if len(kept) == 0 {
			return fmt.Errorf("%w: %s would become unreachable", ErrLastCredential, f.Spec.Email)
		}
		f.Status.Credentials = kept
		return nil
	})
}
