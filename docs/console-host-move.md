# Moving the console to a new host name

This runbook moves the console from one HTTPS host name to another, for example
from `https://console-old.example.com` to `https://console-new.example.com`.
Replace both names with your own everywhere below.

**Read this first: when `RP_ID` changes, every enrolled passkey stops
working.** authd has exactly one relying party: `RP_ID` and `RP_ORIGIN` in its
Deployment (`deploy/kubernetes/authd/deployment.yaml`). A passkey is bound to
the `RP_ID` it was created under. go-webauthn compares the RP ID hash in every
assertion with `RP_ID`, and the browser will not even offer an old-host passkey
on the new host. authd has no password sign-in to fall back on.

**Pre-flight: read the running `RP_ID`.**

```bash
kubectl -n cluster-control get deploy cluster-control-auth \
  -o jsonpath='{range .spec.template.spec.containers[0].env[*]}{.name}={.value}{"\n"}{end}' | grep '^RP_'
```

If the new host is the running `RP_ID` or sits under it (for example
`RP_ID=example.com` and a move from `console-old.example.com` to
`console-new.example.com`), passkeys survive. Do step 0, change **only**
`RP_ORIGIN` in step 3, check that a passkey signs in on the new host, then do
step 8. Skip the rest. The shipped manifest sets `RP_ID` to the full host name,
and then the whole runbook applies.

The order below never leaves the owner without a way in, but only if you keep
to it. The plan was worked out by reading the code, not by running a move.

## What authd allows, and what it does not

These facts set the order. Each one comes from `internal/authd/`.

| Fact | Where | Consequence for the move |
|---|---|---|
| The session cookie `frame_session` is a sealed token holding the e-mail and an expiry, sealed with the key in the `frame-auth-keys` Secret. It does not name a host. `/auth/token` reseals it on every call, so it lasts 12 hours after the last use. | `server_session.go`, `challenge.go` | A browser tab already signed in on the old host **keeps working after the switch**, as long as the old host still reaches the console and `frame-auth-keys` is not rotated. It is your lifeline. |
| The browser keeps that cookie for the host that set it. | host-only cookie, `SameSite=Strict` | A session on the old host gives you nothing on the new host. |
| Enrolling a passkey (`/auth/register/*`) needs a session or an enrolment cookie, and checks the page's origin against `RP_ORIGIN`. | `server_webauthn.go`, `webauthn.go` | After the switch, keys can only be enrolled on the new host. |
| An invitation link is refused once the account holds **any** credential (410). An admin can only mint a fresh link for an account with no credential. | `server_invite.go` | An account that already has a passkey cannot be moved by an invitation. |
| The last credential of an account cannot be revoked (409). | `server_credentials.go`, `Store.RemoveCredential` | An admin cannot empty an account to re-invite it. Only the break-glass kubeconfig can (step 7). |
| An invitation token holds the e-mail and an expiry (24 hours), sealed with the same key. It does not name a host. The link is `RP_ORIGIN` at the moment it is minted, plus `/invite#token=…`. | `server_invite.go`, `challenge.go` | A link minted before the switch still works after it if you replace its host by hand. A link minted after the switch already points at the new host. |
| Invitations create an operator or a viewer only. Promotion to admin goes through the Accounts screen, under the admin's own identity. | `handleInvite`, the FrameUser webhook | The spare admin is invited, then promoted, before it is used. |
| The OIDC issuer (`OIDC_ISSUER_URL`) is the in-cluster Service URL, not the console's host. | `deploy/kubernetes/authd/deployment.yaml` | The uiproxy and the apiserver need no change. |

In practice:

- an account **without** a credential can be moved freely;
- an account **with** a passkey can only be moved by a session copied to the
  new host (step 6) or by the break-glass kubeconfig (step 7).

That is why the spare admin must not enrol until the new host is live.

## 0. Before the day (no risk)

1. **DNS.** Create the record for `console-new.example.com`. If the console
   must not be reachable from the WAN, point it at a private address, as the
   old one probably is. Keep the old record.
2. **TLS.** Issue a certificate whose `dnsNames` include the new name, either
   in a new `Certificate` or by adding the name to the existing one (see
   `deploy/samples/test-cluster/console-ingress.yaml`). If it comes from the
   in-cluster `frame-auth-ca`, every device already trusts it. If it comes from
   a new CA, install that root on every device first.
3. **Ingress.** Serve **both** hosts with the same backend, the
   `cluster-control-ui` Service: two `rules` and both names under `tls.hosts`
   (`deploy/kubernetes/base/ingress.yaml` or your overlay). The console's nginx
   answers any host (`server_name _`), and its CSP is `'self'` only. Nothing in
   the image names a host.
4. **NetworkPolicy.** If the new host is served by the same ingress controller
   on the same nodes, nothing changes. If it goes through a different
   controller, another node, or a new proxy hop, add that source to the
   ingress `ipBlock`s of `deploy/kubernetes/containment/networkpolicy-cluster-control.yaml`.
   In that case, also check `TRUSTED_PROXY_HOPS` on authd: a new proxy that
   appends to `X-Forwarded-For` changes the count, and sign-in throttling
   would then key on the wrong address.
5. **Check the new host loads.** Open `https://console-new.example.com`. The
   login screen should appear with a valid certificate. Signing in **there**
   fails for now, which is expected because `RP_ORIGIN` is still the old host.
6. **Check `frame-auth-keys` will not change.** Nothing in this move rotates
   it. Rotating it would end every session and invalidate every link,
   including your lifeline.

## 1. The spare admin, within 24 hours of the switch

On the old host, signed in as the owner:

1. **Accounts and access → Invite someone.** Use a second address you control (a second
   mailbox, or a plus-address if your provider delivers it), or the address of
   a second trusted person. Choose `operator`.
2. Copy the link and keep it somewhere safe, in your password manager or an
   encrypted note. It is a bearer credential. **Do not open it.** Enrolling a
   key now would bind it to the old host and leave this account stuck like
   every other one.
3. **Promote** the new account to admin from the Accounts screen. You now have
   two enabled admins, one of them with no credential at all.
4. Note the expiry: the link is good for 24 hours from now. If the switch
   slips, mint a fresh one with **New link** on the same row (allowed because
   the account still has no credential).

## 2. Keep the lifeline open

In one browser, stay signed in on `https://console-old.example.com` and leave
that tab open. Do not sign out. If you can, sign in on a second device on the
old host too. Each of these sessions keeps working through the switch (see the
table) and can still invite, reissue links and promote.

## 3. The switch

Edit the authd Deployment, wherever your install sets it:

```yaml
- name: RP_ID
  value: console-new.example.com
- name: RP_ORIGIN
  value: https://console-new.example.com
```

Apply it and wait for `kubectl -n cluster-control rollout status
deploy/cluster-control-auth`. Nothing else changes in the same apply.

About the RP ID: `RP_ID` may also be a parent domain that the new host sits
under (for example `example.com` for `console-new.example.com`). A passkey
created under a parent RP ID keeps working for a later move to another host
under that same domain: only `RP_ORIGIN` would change then (the pre-flight
case). Choose that only for a domain you will keep, and whose other hosts you
trust. authd still accepts only the one `RP_ORIGIN`. go-webauthn does not check
that the origin's host equals `RP_ID`; the browser requires `RP_ID` to be the
host or a registrable suffix of it.

## 4. Enrol the spare admin on the new host

1. Take the link from step 1 and replace the old host with the new one, so it
   reads `https://console-new.example.com/invite#token=…`. The token itself is
   host-free. Alternatively, from the lifeline tab, choose **New link** for that
   account: the new link already carries the new host, because it is built
   from `RP_ORIGIN`.
2. Open it in a browser, enrol a passkey, and label it with the new host's
   name.
3. Sign in on `https://console-new.example.com` with it. You are an admin on
   the new host. **Only now is the switch safe.** Until this step succeeds,
   roll back (below) rather than improvise.

## 5. Second people and other credential-less accounts

For anyone who never enrolled, issue a link from Accounts and access (**New link** for an
existing row, **Invite someone** for a new one). It points at the new host.

## 6. Accounts that already hold a passkey: the session copy

Any account with a live session on the old host, the owner's lifeline tab
included, can add a passkey on the new host without losing anything:

1. In the old-host tab, open the developer tools → Application (Chrome) or
   Storage (Firefox) → Cookies → `https://console-old.example.com`, and copy
   the value of `frame_session`.
2. Open `https://console-new.example.com`. In the same panel, add a cookie
   named `frame_session` with that value, path `/`, `Secure`, `HttpOnly` and
   `SameSite=Strict`. Reload. You are signed in as the same account.
3. **Passkeys → Add passkey.** Label it with the new host's name.
4. Sign out on the new host, then sign in with the new passkey to prove it
   works.

This works because the session is a sealed token that does not name a host.
The copy stays in one browser on one machine, but it is still a bearer
credential: never paste it into a chat or a ticket. Each person does this for
their own account. It is a workaround: see "A proper fix" below.

## 7. Accounts that already hold a passkey and have no session: break-glass

There is no in-product path for these accounts. With the node's own kubeconfig
(`system:masters`, the same break-glass identity as in
[deployment.md](deployment.md)), empty the account's credentials:

```bash
kubectl -n cluster-control get frameusers   # find the account's name
kubectl -n cluster-control patch frameuser <name> --subresource=status \
  --type=merge -p '{"status":{"credentials":null}}'
```

The FrameUser admission webhook matches `frameusers`, not `frameusers/status`,
and a merge patch on `credentials` leaves `status.passwordHash` untouched, so
this goes through for the last admin too.

Then an admin on the new host chooses **New link** on that row and passes the
link on. This throws away the account's old-host passkeys, and with them its
way back if you roll back. Do it **only after step 4 has succeeded**, and do
the owner's own account last, if at all: once a spare admin works on the new
host, the owner can also simply keep using that account.

## 8. Clean up, at the end and not before

Once everyone who needs access has a working new-host passkey:

1. In **Passkeys**, revoke the old-host keys (labelled, or the oldest
   `addedAt`). Revoking is refused only for an account's last key, and each
   account now has a new one.
2. Remove the old host from the Ingress and the certificate, then from DNS.
   The console sets HSTS on the old name for 30 days, without
   `includeSubDomains`, which is harmless once the name is gone.
3. Decide whether the spare admin stays an admin. Demoting it is refused if it
   would leave no enabled admin.

Until this step, rollback stays possible.

## Rollback

Possible at any point before step 8, as long as the old host still has its DNS
record, certificate and Ingress rule:

1. Set `RP_ID` and `RP_ORIGIN` back to the old host and roll authd out again.
2. Sign in on the old host with the old passkeys. They were never removed, so
   they work again.
3. Keys enrolled on the new host stop working. They do no harm. The spare
   admin, if it enrolled only on the new host, is locked out of the old one:
   reset it with step 7 if you need it, or leave it.

Rollback does nothing to an account whose credentials were emptied in step 7.
That account needs a fresh link from an admin on whichever host is live.

## If it goes wrong

| Symptom | Cause | Way out |
|---|---|---|
| Passkey sign-in fails on the new host right after the switch | Expected for every old passkey | Steps 4 to 7 |
| The spare admin's link answers "invalid or has expired" | More than 24 hours old, or `frame-auth-keys` changed | **New link** from the lifeline tab. Without one, roll back. |
| The link answers "already has a credential" | It was opened and a key enrolled before the switch | That account is now like any other: step 6 or 7 |
| Enrolment on the new host fails at once | `RP_ORIGIN` does not match the address bar exactly (scheme, host, port) | Fix the env and roll out again |
| Nobody can sign in anywhere, no lifeline tab | All of the above at once | Roll back. If that does not work, use step 7 with the node's kubeconfig. |

## A proper fix

The move is fragile in one place: an account that already holds a passkey has
no in-product way to get a key on the new host. The session copy in step 6 is
a manual workaround, and step 7 needs cluster-admin. The smallest code change
that removes both, not implemented here:

- a session-only route, for example `POST /auth/enrol-link`, that seals a
  short-lived (15 minutes) token under a new purpose for **the caller's own
  account**, taken from the session and never from the request body;
- `/auth/invite/accept` grants the usual enrolment cookie for that purpose even
  when the account already holds credentials;
- a "Continue on another host or device" button in Passkeys that shows the
  link.

This hands the holder of a live session nothing new: they can already enrol
another key while signed in. It only carries that ability across hosts. Its
tests should prove the route refuses an enrolment-only cookie, ignores any
account named in the body, and that the token cannot be used as a session or
as an invitation.

Serving two relying parties at once (`RP_ID` and `RP_ORIGIN` lists) would not
help on its own: the session still could not cross hosts.
