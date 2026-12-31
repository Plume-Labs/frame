/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1beta1

import (
	"context"
	"fmt"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthusers,verbs=get;list;watch

// SetupHearthUserWebhookWithManager registers the webhook for HearthUser.
func SetupHearthUserWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &hearthrackv1beta1.HearthUser{}).
		WithValidator(&HearthUserCustomValidator{Client: mgr.GetClient()}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-hearthrack-com-v1beta1-hearthuser,mutating=false,failurePolicy=fail,matchPolicy=Equivalent,sideEffects=None,groups=hearthrack.com,resources=hearthusers,verbs=create;update;delete,versions=v1beta1,name=vhearthuser-v1beta1.kb.io,admissionReviewVersions=v1

// HearthUserCustomValidator keeps at least one admin in existence, keeps
// status.passwordHash off every write path except the status subresource, and
// keeps spec.role changes in the hands of admins.
//
// This lives at admission rather than inside authd because authd is not the
// only writer: admins create, delete and re-role accounts straight through the
// apiserver under their own identity, and kubectl bypasses authd entirely.
// Admission is the only chokepoint every write passes through.
type HearthUserCustomValidator struct {
	Client client.Client
}

func (v *HearthUserCustomValidator) ValidateCreate(ctx context.Context, obj *hearthrackv1beta1.HearthUser) (admission.Warnings, error) {
	// A create carries no old object, so any hash on it is a hash the creator
	// chose. At v1beta1 the apiserver has already cleared status by the time
	// admission runs (PrepareForCreate precedes validating admission), so this
	// is a second line of defence.
	if err := guardPasswordHash(ctx, "", obj.Status.PasswordHash); err != nil {
		return nil, err
	}
	// Before the role branch, so it covers every create and not just the
	// admin ones: an invited viewer claiming an admin's address is the whole
	// attack, and it carries spec.role: viewer.
	if err := v.requireEmailUnclaimed(ctx, obj.Spec.Email, obj.Name); err != nil {
		return nil, err
	}
	if obj.Spec.Role != hearthrackv1beta1.RoleAdmin {
		return nil, nil
	}
	// The other half of C4. requireAdminRequester below was added only to
	// ValidateUpdate, but hearthuser-editor-role grants create as well as
	// update, so a principal holding it could sidestep the update guard
	// entirely by creating a brand-new HearthUser at their own email with
	// spec.role: admin instead of patching one into an existing account.
	// Same rule, applied to the other write that can set spec.role: admin.
	//
	// Bootstrap is the one legitimate create of an admin HearthUser that is
	// never made by an admin — there isn't one yet to be one. It is not
	// exempted by identity (this stays independent of authd's ServiceAccount
	// name or namespace); it is exempted by the same fact authd's own gate
	// rests on: AdminCount() == 0 (server_bootstrap.go). Once one admin
	// HearthUser exists, both doors are shut — authd's on the next
	// /auth/bootstrap request, this one on the next create — and neither
	// reopens if the other is bypassed.
	anyAdmin, err := v.anyAdminExists(ctx)
	if err != nil {
		return nil, err
	}
	if !anyAdmin {
		return nil, nil
	}
	return nil, requireAdminRequester(ctx, fmt.Sprintf("create a HearthUser with spec.role: %q", obj.Spec.Role))
}

func (v *HearthUserCustomValidator) ValidateUpdate(ctx context.Context, oldObj, newObj *hearthrackv1beta1.HearthUser) (admission.Warnings, error) {
	if err := guardPasswordHash(ctx, oldObj.Status.PasswordHash, newObj.Status.PasswordHash); err != nil {
		return nil, err
	}
	// Before the last-admin rule, not after it: whether another admin exists
	// is not something to tell a caller who has no business changing a role
	// in the first place.
	if oldObj.Spec.Role != newObj.Spec.Role {
		action := fmt.Sprintf("change spec.role from %q to %q", oldObj.Spec.Role, newObj.Spec.Role)
		if err := requireAdminRequester(ctx, action); err != nil {
			return nil, err
		}
	}
	// spec.state takes the same guard as spec.role, for the same reason.
	// Switching an account off ends every session it holds within one token
	// lifetime (requireIssuable in internal/authd/state.go refuses /auth/token
	// for it), so "who may disable" is exactly as privilege-affecting as "who
	// may demote", and leaving it ungoverned would hand anyone with `patch
	// hearthusers` the ability to lock every colleague out one at a time.
	//
	// Compared by isEnabled, not by string equality: "" and "enabled" are the
	// same meaning (see isEnabled below), and this is the one place in the
	// file whose entire subject is that equivalence. A raw
	// oldObj.Spec.State != newObj.Spec.State here would refuse a "" ->
	// "enabled" write — a semantic no-op — with a message that itself renders
	// both sides as "enabled", which is confusing to read and wrong to log.
	if isEnabled(oldObj.Spec.State) != isEnabled(newObj.Spec.State) {
		action := fmt.Sprintf("change spec.state from %q to %q",
			stateOrEnabled(oldObj.Spec.State), stateOrEnabled(newObj.Spec.State))
		if err := requireAdminRequester(ctx, action); err != nil {
			return nil, err
		}
	}
	// spec.email takes the same guard as spec.role and spec.state, and closes
	// the last identity-bearing field that had none.
	//
	// The address is not a label on the account; it *is* the account, as far
	// as every later resolution is concerned. setSessionFor seals it into the
	// session cookie, and sessionUser hands it to Store.ByEmail — which
	// matches exactly and returns the first match in list order, semantics
	// this branch reaffirmed and documented as load-bearing. So a principal
	// holding only `patch hearthusers` could repoint *their own* HearthUser's
	// spec.email at an admin's address, sign in with their own passkey
	// (ByCredentialID still finds their object, correctly), and have the next
	// /auth/token mint a token carrying the admin's email and role. RBAC is
	// the first half of the answer; this is the half that holds when RBAC is
	// wrong, exactly as for spec.role.
	//
	// Compared exactly, not with EqualFold: a case-only rewrite still changes
	// the stored string, and ByEmail matches exactly, so "alice@example.com"
	// -> "Alice@example.com" is a real change of who that record resolves as.
	if oldObj.Spec.Email != newObj.Spec.Email {
		action := fmt.Sprintf("change spec.email from %q to %q", oldObj.Spec.Email, newObj.Spec.Email)
		if err := requireAdminRequester(ctx, action); err != nil {
			return nil, err
		}
		// Only on a change. Checking every update would freeze an object that
		// already collides — including the ability to disable it — which is
		// the opposite of what a rule protecting identity should do.
		if err := v.requireEmailUnclaimed(ctx, newObj.Spec.Email, newObj.Name); err != nil {
			return nil, err
		}
	}
	// Disabling an admin removes them from the pool of people who can
	// authorize anything, exactly as a demotion does, so the last-admin rule
	// covers it too. Keyed on oldObj.Spec.Role, not newObj.Spec.Role: the
	// rule means "this account is an admin and is being switched off", and
	// the two roles differ in exactly one write — a promotion combined with a
	// disable (e.g. viewer/enabled -> admin/disabled) — which removes nobody
	// from the admin pool and must not be refused by a rule about removing
	// admins.
	if oldObj.Spec.Role == hearthrackv1beta1.RoleAdmin &&
		isEnabled(oldObj.Spec.State) && !isEnabled(newObj.Spec.State) {
		return nil, v.requireAnotherAdmin(ctx, oldObj.Name)
	}
	// Only a demotion can remove an admin; anything else leaves the count alone.
	if oldObj.Spec.Role != hearthrackv1beta1.RoleAdmin || newObj.Spec.Role == hearthrackv1beta1.RoleAdmin {
		return nil, nil
	}
	return nil, v.requireAnotherAdmin(ctx, oldObj.Name)
}

// isEnabled reads spec.state the way authd does: the empty string is enabled,
// because the CRD defaults the field and its enum admits no third word, so ""
// only ever means "written by something that did not go through defaulting".
// The two readings must agree — a webhook that counted "" as disabled would
// refuse writes authd would have honoured, and vice versa.
func isEnabled(state string) bool { return state != hearthrackv1beta1.StateDisabled }

// stateOrEnabled renders spec.state for a human-readable refusal, spelling the
// empty string as what it actually means.
func stateOrEnabled(state string) string {
	if state == "" {
		return hearthrackv1beta1.StateEnabled
	}
	return state
}

// Groups that count as "already an admin" for the purpose of changing a role.
//
// adminGroup is the group the uiproxy impersonates a HearthUser with
// spec.role: admin into (GroupForRole in internal/authd/issuer.go, plus the
// `hearthrack:` prefix the proxy applies). Under impersonation the apiserver puts
// the *impersonated* identity in the AdmissionReview, so this is the caller
// as the console knows them.
//
// clusterAdminGroup is the break-glass path. The node's own kubeconfig is
// what docs/deployment.md sends an operator to when a rollout strands the
// first admin, and it is the only way back from an empty HearthUser list —
// where, by definition, no hearthrack:admins member exists to authorize anything.
// A guard that refused it would be the thing that made a lockout permanent.
const (
	adminGroup        = "hearthrack:admins"
	clusterAdminGroup = "system:masters"
)

// requireAdminRequester refuses an action that affects who holds the admin
// role, made by anyone who is not already an admin. action names the write
// being refused, in a form that reads naturally after "refusing to" and
// "may" — e.g. `change spec.role from "viewer" to "admin"`, or
// `delete admin HearthUser "alice"`.
//
// This is the second half of the fix for the promotion path the whole-branch
// review found (C4). The first half is RBAC: hearthuser-editor-role is no
// longer in the editor tier, so an operator cannot send the request at all.
// This half is what holds when RBAC is wrong — a re-added tier label, a
// hand-made binding, a kubeconfig issued to the wrong person. Without it the
// only rule on spec.role was the last-admin guard, which returns nil on its
// first clause for every write that is not a demotion: a self-promotion to
// admin was explicitly allowed, and one token lifetime later the account
// carried hearthrack:admins. Both ValidateCreate and ValidateUpdate call this,
// because hearthuser-editor-role grants both verbs and either one alone can
// mint or hijack an admin.
//
// Fails closed. An admission request with no UserInfo, or no request in the
// context at all, is not evidence that the caller is an admin.
func requireAdminRequester(ctx context.Context, action string) error {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return fmt.Errorf("refusing to %s: cannot identify who is making the request (%w)", action, err)
	}
	for _, g := range req.UserInfo.Groups {
		if g == adminGroup || g == clusterAdminGroup {
			return nil
		}
	}
	return fmt.Errorf(
		"refusing to %s: %q is not an admin. "+
			"Only a member of %s (a HearthUser with spec.role: admin) or %s may do this — "+
			"otherwise anyone who can create or patch a HearthUser can make themselves an admin, "+
			"and anyone who can delete one can remove an admin who is not the last one",
		action, req.UserInfo.Username, adminGroup, clusterAdminGroup)
}

// anyAdminExists reports whether any HearthUser currently holds the admin
// role. Used only to detect the bootstrap window (no admin exists yet) so
// that ValidateCreate can tell it apart from every later create, which must
// come from an existing admin.
//
// Deliberately counts disabled admins, unlike requireAnotherAdmin. The two
// functions answer different questions: requireAnotherAdmin asks whether
// someone can still *sign in* to authorize the cluster, so a disabled admin
// must not count. anyAdminExists asks whether the admin role has ever been
// claimed, so that create stays shut once it has. If anyAdminExists ignored
// disabled admins, a cluster whose sole admin is disabled would look
// admin-less to this check and reopen the create-an-admin bootstrap window to
// any caller — a second way to mint an admin, and a worse failure than the
// lockout that state was meant to relieve. Do not "fix" this to match
// requireAnotherAdmin; that is the regression, not the inconsistency.
//
// Fails closed the same way requireAnotherAdmin does: a listing failure is
// returned as an error rather than treated as "no admin", which would widen
// the create guard into a second bootstrap window instead of narrowing it.
func (v *HearthUserCustomValidator) anyAdminExists(ctx context.Context) (bool, error) {
	var users hearthrackv1beta1.HearthUserList
	if err := v.Client.List(ctx, &users); err != nil {
		return false, fmt.Errorf("cannot verify existing admins: %w", err)
	}
	for _, u := range users.Items {
		if u.Spec.Role == hearthrackv1beta1.RoleAdmin {
			return true, nil
		}
	}
	return false, nil
}

func (v *HearthUserCustomValidator) ValidateDelete(ctx context.Context, obj *hearthrackv1beta1.HearthUser) (admission.Warnings, error) {
	if obj.Spec.Role != hearthrackv1beta1.RoleAdmin {
		return nil, nil
	}
	// Deleting an admin HearthUser is a privilege-affecting write in its own
	// right, not just a stand-in for the demotion ValidateUpdate already
	// guards: it removes a principal from hearthrack:admins using only `delete`,
	// with no need to touch spec.role at all, and — unlike a demotion — the
	// last-admin check below does not stop it when a second admin remains.
	// Before this, a non-admin holding hearthuser-editor-role could delete any
	// admin HearthUser except the very last one.
	//
	// Scoped to admin-role HearthUsers, not every delete: authd's own
	// ServiceAccount never deletes HearthUsers at all — deploy/kubernetes/authd/rbac.yaml
	// grants it get, list, watch and create, and no delete verb — so this
	// cannot break bootstrap or any normal authd write path. Deleting a
	// non-admin account is unaffected, including with no admin in existence
	// at all (there is nothing privilege-affecting to protect in that case).
	if err := requireAdminRequester(ctx, fmt.Sprintf("delete admin HearthUser %q", obj.Name)); err != nil {
		return nil, err
	}
	return nil, v.requireAnotherAdmin(ctx, obj.Name)
}

// guardPasswordHash refuses a main-resource write that would set, change or
// clear status.passwordHash. The apiserver already strips status from such a
// write; the guard keeps the rule true should that ever stop holding.
func guardPasswordHash(ctx context.Context, oldHash, newHash string) error {
	if newHash == oldHash {
		return nil
	}

	// The webhook rule deliberately selects `hearthusers` and not
	// `hearthusers/status`, so today every request reaching this function is a
	// main-resource write. The check is here so that stays true by decision
	// rather than by accident: adding the subresource to the rule later — to
	// run the last-admin guard on status writes, say — must not break authd,
	// which is the field's one legitimate writer.
	if req, err := admission.RequestFromContext(ctx); err == nil && req.SubResource == "status" {
		return nil
	}

	if newHash == "" {
		return fmt.Errorf(
			"refusing to clear status.passwordHash: this write does not carry the stored hash, " +
				"which destroys the account's password with a success response. " +
				"Patch the field instead of replacing the object, or write it through the " +
				"v1beta1 hearthusers/status subresource")
	}
	return fmt.Errorf(
		"refusing to change status.passwordHash on the main resource: it is credential material " +
			"and only the v1beta1 hearthusers/status subresource may write it (F11)")
}

// requireAnotherAdmin fails unless some *enabled* admin other than `excluding`
// exists.
//
// Enabled is load-bearing, not decoration. A disabled admin cannot obtain a
// token by any route — authd refuses all four identity-issuing paths for it —
// so counting one as the admin who remains would allow the last usable admin
// to be demoted, deleted or switched off, leaving a console nobody can enter
// and a recovery that runs through the node's kubeconfig.
// requireEmailUnclaimed refuses a write that would leave two HearthUsers
// claiming the same mailbox, excluding the object making the write from the
// comparison so that an account's own address never collides with itself.
//
// Case-insensitive, and that is the point rather than a convenience. The
// collision that matters is not "the same string", it is "the same mailbox":
// exact-match uniqueness would happily admit "Alice@Example.com" beside
// "alice@example.com", and Store.ByEmail — exact by design, so that a
// verified credential resolves to the account that actually holds it, never
// to a case-variant — would then resolve the pair by whichever object name
// sorts first in the list. Uniqueness here is what makes ByEmail's
// exactness safe: it guarantees the exact match is also the only match.
//
// This is the create-side complement of authd's own inviteeAlreadyExists
// (internal/authd/server_invite.go), which asks the identical question one
// layer up so an admin gets a 409 naming the conflict instead of an opaque
// admission failure. That check governs one route on one writer; this one
// governs every writer, including kubectl and any principal holding
// `create`/`patch hearthusers` directly, which is the threat model the rest
// of this file is written to.
//
// Fails closed, like requireAnotherAdmin and anyAdminExists: an unreadable
// list is not evidence that an address is free.
func (v *HearthUserCustomValidator) requireEmailUnclaimed(ctx context.Context, email, excluding string) error {
	// An empty address cannot collide and is not this rule's business: the
	// CRD's own Pattern on spec.email is what refuses it, and duplicating
	// that judgement here would give the same write two different refusals
	// depending on which validator ran first.
	if email == "" {
		return nil
	}
	var users hearthrackv1beta1.HearthUserList
	if err := v.Client.List(ctx, &users); err != nil {
		return fmt.Errorf("cannot verify that %q is unclaimed: %w", email, err)
	}
	for _, u := range users.Items {
		if u.Name != excluding && strings.EqualFold(u.Spec.Email, email) {
			return fmt.Errorf(
				"refusing to set spec.email to %q: that address is already claimed by HearthUser %q. "+
					"Two accounts sharing an address, in any casing, resolve to each other by list "+
					"order at sign-in, so whoever holds either credential can be issued the other's "+
					"identity and role",
				email, u.Name)
		}
	}
	return nil
}

func (v *HearthUserCustomValidator) requireAnotherAdmin(ctx context.Context, excluding string) error {
	var users hearthrackv1beta1.HearthUserList
	if err := v.Client.List(ctx, &users); err != nil {
		// Fail closed: an unreadable list is not evidence that another admin
		// exists, and guessing wrong here locks everyone out of the UI.
		return fmt.Errorf("cannot verify remaining admins: %w", err)
	}
	for _, u := range users.Items {
		if u.Name != excluding && u.Spec.Role == hearthrackv1beta1.RoleAdmin && isEnabled(u.Spec.State) {
			return nil
		}
	}
	return fmt.Errorf("refusing to remove the last admin (%s): no other enabled account holds the admin role", excluding)
}
