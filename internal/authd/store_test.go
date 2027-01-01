package authd

import (
	"context"
	stderrors "errors"
	"testing"

	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

func storeWith(t *testing.T, users ...*hearthrackv1beta1.HearthUser) *Store {
	t.Helper()
	s := scheme.Scheme
	if err := hearthrackv1beta1.AddToScheme(s); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	b := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&hearthrackv1beta1.HearthUser{})
	for _, u := range users {
		b = b.WithObjects(u)
	}
	return NewStore(b.Build(), "cluster-control")
}

func fixture(name, email, role string, creds ...hearthrackv1beta1.WebAuthnCredential) *hearthrackv1beta1.HearthUser {
	return &hearthrackv1beta1.HearthUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "cluster-control"},
		Spec:       hearthrackv1beta1.HearthUserSpec{Email: email, Role: role},
		Status:     hearthrackv1beta1.HearthUserStatus{Credentials: creds},
	}
}

func TestByEmailFindsAndMisses(t *testing.T) {
	s := storeWith(t, fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin))
	got, err := s.ByEmail(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatalf("ByEmail: %v", err)
	}
	if got.Name != "alice" {
		t.Fatalf("got %q", got.Name)
	}
	if _, err := s.ByEmail(context.Background(), "nobody@example.com"); !stderrors.Is(err, ErrUserNotFound) {
		t.Fatalf("want ErrUserNotFound, got %v", err)
	}
}

// TestByEmailDoesNotConflateAccountsThatDifferOnlyByCase pins ByEmail as an
// identity-resolution lookup, not a duplicate-detection one: given two
// accounts whose addresses differ only in case (a pair the admission webhook
// does not itself refuse for an out-of-band kubectl write — see
// requireAdminRequester's own doc comment), a query for one account's exact
// address must resolve to that account and no other, never to whichever
// case-variant happens to sort first in Store.list.
//
// A version of ByEmail that matches with strings.EqualFold instead of ==
// fails this: it returns the first EqualFold match regardless of which
// account the caller actually asked for, so — depending on object-name
// ordering — querying the viewer's exact address could resolve to the admin
// account instead. That is exactly the escalation this test exists to catch:
// a session sealed for the viewer's address being handed the admin's
// HearthUser on the next request.
func TestByEmailDoesNotConflateAccountsThatDifferOnlyByCase(t *testing.T) {
	viewer := fixture("bob-viewer", "bob@example.com", hearthrackv1beta1.RoleViewer)
	admin := fixture("bob-admin", "Bob@Example.com", hearthrackv1beta1.RoleAdmin)
	s := storeWith(t, viewer, admin)

	got, err := s.ByEmail(context.Background(), "bob@example.com")
	if err != nil {
		t.Fatalf("ByEmail(bob@example.com): %v", err)
	}
	if got.Name != "bob-viewer" || got.Spec.Role != hearthrackv1beta1.RoleViewer {
		t.Fatalf("ByEmail(bob@example.com) resolved to %q (role %q), want bob-viewer (role viewer) — "+
			"an exact-address lookup must not return whichever case-variant sorts first",
			got.Name, got.Spec.Role)
	}

	got, err = s.ByEmail(context.Background(), "Bob@Example.com")
	if err != nil {
		t.Fatalf("ByEmail(Bob@Example.com): %v", err)
	}
	if got.Name != "bob-admin" || got.Spec.Role != hearthrackv1beta1.RoleAdmin {
		t.Fatalf("ByEmail(Bob@Example.com) resolved to %q (role %q), want bob-admin (role admin)",
			got.Name, got.Spec.Role)
	}
}

func TestByCredentialID(t *testing.T) {
	cred := hearthrackv1beta1.WebAuthnCredential{ID: "cred-1", PublicKey: "pk", SignCount: 7}
	s := storeWith(t, fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, cred))
	got, err := s.ByCredentialID(context.Background(), "cred-1")
	if err != nil {
		t.Fatalf("ByCredentialID: %v", err)
	}
	if got.Name != "alice" {
		t.Fatalf("got %q", got.Name)
	}
	if _, err := s.ByCredentialID(context.Background(), "unknown"); !stderrors.Is(err, ErrUserNotFound) {
		t.Fatalf("want ErrUserNotFound, got %v", err)
	}
}

func TestUpdateSignCount(t *testing.T) {
	cred := hearthrackv1beta1.WebAuthnCredential{ID: "cred-1", PublicKey: "pk", SignCount: 7}
	u := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, cred)
	s := storeWith(t, u)
	if err := s.UpdateSignCount(context.Background(), u, "cred-1", 9); err != nil {
		t.Fatalf("UpdateSignCount: %v", err)
	}
	got, _ := s.ByEmail(context.Background(), "alice@example.com")
	if got.Status.Credentials[0].SignCount != 9 {
		t.Fatalf("counter = %d, want 9", got.Status.Credentials[0].SignCount)
	}
}

// TestRemoveCredentialKeepsLastKeyWhateverPasswordAuthSays pins that the
// last-credential guard no longer reads spec.passwordAuth. It used to let
// passwordAuth: enabled through, when POST /auth/login/password was a way in;
// authd serves no password login now, so with that exemption left in place an
// account marked enabled could revoke its only key and strand itself. The
// "enabled" case is the one that fails if the exemption comes back; the zero
// value and "disabled" are there so a narrower guard cannot pass either.
func TestRemoveCredentialKeepsLastKeyWhateverPasswordAuthSays(t *testing.T) {
	for _, mode := range []string{"", hearthrackv1beta1.PasswordDisabled, hearthrackv1beta1.PasswordEnabled} {
		cred := hearthrackv1beta1.WebAuthnCredential{ID: "only", PublicKey: "pk"}
		u := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, cred)
		u.Spec.PasswordAuth = mode
		s := storeWith(t, u)
		err := s.RemoveCredential(context.Background(), u, "only")
		if !stderrors.Is(err, ErrLastCredential) {
			t.Fatalf("passwordAuth=%q: RemoveCredential of the last key = %v, want ErrLastCredential", mode, err)
		}
		got, _ := s.ByEmail(context.Background(), "alice@example.com")
		if len(got.Status.Credentials) != 1 {
			t.Fatalf("passwordAuth=%q: a refused removal removed the key anyway: %v", mode, got.Status.Credentials)
		}
	}
}

func TestRemoveCredentialRemovesANonLastKey(t *testing.T) {
	u := fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin,
		hearthrackv1beta1.WebAuthnCredential{ID: "one", PublicKey: "pk1"},
		hearthrackv1beta1.WebAuthnCredential{ID: "two", PublicKey: "pk2"})
	s := storeWith(t, u)
	if err := s.RemoveCredential(context.Background(), u, "one"); err != nil {
		t.Fatalf("RemoveCredential: %v", err)
	}
	got, _ := s.ByEmail(context.Background(), "alice@example.com")
	if len(got.Status.Credentials) != 1 || got.Status.Credentials[0].ID != "two" {
		t.Fatalf("credentials after removal = %v, want only \"two\"", got.Status.Credentials)
	}
}

func TestAdminCount(t *testing.T) {
	s := storeWith(t,
		fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin),
		fixture("bob", "bob@example.com", hearthrackv1beta1.RoleViewer),
	)
	n, err := s.AdminCount(context.Background())
	if err != nil {
		t.Fatalf("AdminCount: %v", err)
	}
	if n != 1 {
		t.Fatalf("AdminCount = %d, want 1", n)
	}
}

func cred(id string, count uint32) hearthrackv1beta1.WebAuthnCredential {
	return hearthrackv1beta1.WebAuthnCredential{ID: id, SignCount: count}
}

// A request that read the account before another request changed it must not
// overwrite that change, nor fail with a conflict.
func TestStatusWritesFromAStaleReadKeepTheConcurrentChange(t *testing.T) {
	ctx := context.Background()
	s := storeWith(t, fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, cred("a", 1)))
	stale, err := s.ByEmail(ctx, "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := s.ByEmail(ctx, "alice@example.com")
	if err := s.AddCredential(ctx, other, cred("b", 0)); err != nil {
		t.Fatalf("concurrent enrolment: %v", err)
	}

	if err := s.UpdateSignCount(ctx, stale, "a", 7); err != nil {
		t.Fatalf("UpdateSignCount from a stale read: %v", err)
	}
	got, _ := s.ByEmail(ctx, "alice@example.com")
	if len(got.Status.Credentials) != 2 {
		t.Fatalf("the concurrent enrolment was lost: %+v", got.Status.Credentials)
	}
	if got.Status.Credentials[0].SignCount != 7 {
		t.Fatalf("sign count not stored: %+v", got.Status.Credentials)
	}
	if len(stale.Status.Credentials) != 2 {
		t.Fatalf("the caller's copy was not refreshed: %+v", stale.Status.Credentials)
	}
}

func TestUpdateSignCountNeverLowersTheCounter(t *testing.T) {
	ctx := context.Background()
	s := storeWith(t, fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, cred("a", 9)))
	u, _ := s.ByEmail(ctx, "alice@example.com")
	if err := s.UpdateSignCount(ctx, u, "a", 3); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ByEmail(ctx, "alice@example.com")
	if got.Status.Credentials[0].SignCount != 9 {
		t.Fatalf("counter lowered to %d", got.Status.Credentials[0].SignCount)
	}
}

// The last-credential guard must judge the stored account, not the caller's
// possibly stale copy.
func TestRemoveCredentialGuardJudgesTheStoredState(t *testing.T) {
	ctx := context.Background()
	s := storeWith(t, fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, cred("a", 0), cred("b", 0)))
	stale, _ := s.ByEmail(ctx, "alice@example.com")
	other, _ := s.ByEmail(ctx, "alice@example.com")
	if err := s.RemoveCredential(ctx, other, "b"); err != nil {
		t.Fatal(err)
	}
	// stale still shows two keys, so a check on it would allow removing "a".
	if err := s.RemoveCredential(ctx, stale, "a"); !stderrors.Is(err, ErrLastCredential) {
		t.Fatalf("want ErrLastCredential, got %v", err)
	}
}

// A conflict between the read and the write is retried instead of surfacing.
func TestStatusWriteRetriesAConflict(t *testing.T) {
	ctx := context.Background()
	sch := scheme.Scheme
	if err := hearthrackv1beta1.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	conflicts := 1
	c := fake.NewClientBuilder().WithScheme(sch).
		WithStatusSubresource(&hearthrackv1beta1.HearthUser{}).
		WithObjects(fixture("alice", "alice@example.com", hearthrackv1beta1.RoleAdmin, cred("a", 1))).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(
				ctx context.Context, cl client.Client, sub string, obj client.Object,
				o ...client.SubResourceUpdateOption,
			) error {
				if conflicts > 0 {
					conflicts--
					return errors.NewConflict(schema.GroupResource{Resource: "hearthusers"}, obj.GetName(), stderrors.New("stale"))
				}
				return cl.SubResource(sub).Update(ctx, obj, o...)
			},
		}).Build()
	s := NewStore(c, "cluster-control")
	u, _ := s.ByEmail(ctx, "alice@example.com")
	if err := s.UpdateSignCount(ctx, u, "a", 5); err != nil {
		t.Fatalf("a single conflict must be retried, got %v", err)
	}
	got, _ := s.ByEmail(ctx, "alice@example.com")
	if got.Status.Credentials[0].SignCount != 5 {
		t.Fatalf("write lost: %+v", got.Status.Credentials)
	}
}
