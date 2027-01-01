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
| The session cookie `hearthrack_session` is a sealed token holding the e-mail and an expiry, sealed with the key in the `hearthrack-auth-keys` Secret. It does not name a host. `/auth/token` reseals it on every call, so it lasts 12 hours after the last use. | `server_session.go`, `challenge.go` | A browser tab already signed in on the old host **keeps working after the switch**, as long as the old host still reaches the console and `hearthrack-auth-keys` is not rotated. It is your lifeline. |
| The browser keeps that cookie for the host that set it. | host-only cookie, `SameSite=Strict` | A session on the old host gives you nothing on the new host. |
| Enrolling a passkey (`/auth/register/*`) needs a session or an enrolment cookie, and checks the page's origin against `RP_ORIGIN`. | `server_webauthn.go`, `webauthn.go` | After the switch, keys can only be enrolled on the new host. |
| An invitation link is refused once the account holds **any** credential (410). An admin can only mint a fresh link for an account with no credential. | `server_invite.go` | An account that already has a passkey cannot be moved by an invitation. |
| Any signed-in user can make an **enrolment link** for their own account (Passkeys → **Add a key on another address**): 10 minutes, one key, built on `RP_ORIGIN` at the moment it is made. It dies at the account's next write, a sign-in elsewhere that advances a key's counter included. It ignores `status.passwordHash`. | `server_enrol_link.go` | An account with a passkey and a live session on the old host moves itself (step 6). Make the link **after** the switch: before it, the link points at the old host. |
| The last credential of an account cannot be revoked (409). | `server_credentials.go`, `Store.RemoveCredential` | An admin cannot empty an account to re-invite it. The break-glass kubeconfig can empty it (step 7), but a link still needs an admin signed in somewhere. |
| An admin can mint a link only for an account with no credential **and no `status.passwordHash`** (410 otherwise). | `handleInviteLink`, `handleInviteAccept` | An account carrying a password hash, from before passkeys or set by hand, can never get a link. Check for one before the day (step 0). |
| `/auth/bootstrap` answers 404 as soon as any admin exists, and the webhook refuses to remove or demote the last enabled admin, `system:masters` included. | `server_bootstrap.go`, `hearthuser_webhook.go` | Once admins exist, nothing in the product creates a fresh first admin. |
| An invitation token holds the e-mail and an expiry (24 hours), sealed with the same key. It does not name a host. The link is `RP_ORIGIN` at the moment it is minted, plus `/invite#token=…`. | `server_invite.go`, `challenge.go` | A link minted before the switch still works after it if you replace its host by hand. A link minted after the switch already points at the new host. |
| Invitations create an operator or a viewer only. Promotion to admin goes through the Accounts screen, under the admin's own identity. | `handleInvite`, the HearthUser webhook | The spare admin is invited, then promoted, before it is used. |
| The OIDC issuer (`OIDC_ISSUER_URL`) is the in-cluster Service URL, not the console's host. | `deploy/kubernetes/authd/deployment.yaml` | The uiproxy and the apiserver need no change. |

In practice:

- an account **without** a credential can be moved freely;
- an account **with** a passkey moves itself with an enrolment link made from
  a session still open on the old host (step 6). Without such a session, it
  can only be emptied with the break-glass kubeconfig and re-invited by an
  admin who is **already signed in** (step 7).

**Step 7 is not a way back in.** "New link" needs an admin session, bootstrap
is closed, and the last admin cannot be removed. If no admin holds a session
on any host and rollback is impossible, nothing in the product gets you back.
So: no step 7 and no step 8 until step 4 has succeeded **and** a second admin
session is open (the lifeline tab, or a second device on the new host). And
the spare admin must not enrol until the new host is live.

## 0. Before the day (no risk)

1. **DNS.** Create the record for `console-new.example.com`. If the console
   must not be reachable from the WAN, point it at a private address, as the
   old one probably is. Keep the old record.
2. **TLS and Ingress.** Serve **both** hosts with the same backend, the
   `cluster-control-ui` Service. The console's nginx answers any host
   (`server_name _`) and its CSP is `'self'` only: nothing in the image names a
   host. How depends on where the new name resolves.

   - **Public address, base Ingress** (`deploy/kubernetes/base/ingress.yaml`,
     annotated `cert-manager.io/cluster-issuer: letsencrypt-prod`). Add the new
     name to the existing `tls[0].hosts` and add a second `rules` entry for it.
     cert-manager's ingress-shim reissues `cluster-control-tls` for both names
     through HTTP-01, which needs Let's Encrypt to reach the new name on port
     80.
   - **Private address** (the console is LAN-only). HTTP-01 cannot succeed:
     Let's Encrypt never reaches the name. Do **not** add the name to the
     annotated Ingress, because ingress-shim would then try, fail, and retry
     forever on the certificate that serves the old host. Instead, create a
     **separate** Ingress for the new host, with no `cert-manager.io/*`
     annotation, the same `ingressClassName`, one `rules` entry, and its own
     `tls` entry whose `secretName` is a new Secret (for example
     `console-new-tls`). Issue that Secret with your own `Certificate`, from a
     DNS-01 issuer or from the in-cluster `hearthrack-auth-ca`.
     `deploy/samples/test-cluster/console-ingress.yaml` is exactly this shape.
     A certificate from `hearthrack-auth-ca` is already trusted by every device that
     signs in today. A new CA's root must be installed on every device first.

   Before going further, check that the certificate is issued and actually
   served:

   ```bash
   kubectl -n cluster-control get certificate        # READY must be True for the one serving the new name
   kubectl -n cluster-control describe certificate <name> | grep -A3 'DNS Names'
   openssl s_client -connect console-new.example.com:443 \
     -servername console-new.example.com </dev/null 2>/dev/null \
     | openssl x509 -noout -subject -ext subjectAltName
   ```

   The certificate for the old host must still be `READY True` too.
3. **Accounts that can never be moved by a link.** Read-only check (prints a
   yes/no, never the hash itself):

   ```bash
   kubectl -n cluster-control get hearthusers -o json | jq -r '.items[] |
     [.metadata.name, .spec.role, ((.status.credentials // []) | length),
      (if (.status.passwordHash // "") != "" then "password" else "-" end)] | @tsv'
   ```

   An account marked `password` can never get an invitation link, even after
   step 7. Its owner must move by an enrolment link from a live session
   (step 6), or keep a credential that still works. If that account is the owner's only admin, the spare admin of
   step 1 is not optional.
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
6. **Check `hearthrack-auth-keys` will not change.** Nothing in this move rotates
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
table) and can still invite, reissue links, promote, and make an enrolment
link for its own account (step 6).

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

## 6. Accounts that already hold a passkey: the enrolment link

Any account with a live session on the old host, the owner's lifeline tab
included, can add a passkey on the new host without losing anything. Each
person does this for their own account; an admin cannot do it for someone
else.

1. **After the switch (step 3)**, in the old-host tab: **Passkeys → Add a key
   on another address**. The link shown reads
   `https://console-new.example.com/enrol#token=…`: it is built from
   `RP_ORIGIN`, which is now the new host. A link made before the switch points
   at the old host and is of no use here.
2. Copy it and open it within 10 minutes on the new host, in a browser that is
   not signed in there. It is a bearer credential for one key on your account:
   keep it to yourself, never in a chat or a ticket.
3. **Continue.** The page names the account the key will join. If it is not
   yours, stop: someone sent you a link to their own account.
4. Name the key after the new host, and enrol it.
5. Sign in on the new host with the new passkey to prove it works.

The link works once: it dies when the key is enrolled, and also at any other
write to the account in the meantime (a role change, or a sign-in elsewhere
that advances a key's counter). Then make a new one. The old-host session is
untouched throughout and stays your lifeline.

**Fallback: the session copy.** If the console in use predates the enrolment
link, copy the session instead. In the old-host tab, open the developer tools →
Application (Chrome) or Storage (Firefox) → Cookies →
`https://console-old.example.com` and copy the value of `hearthrack_session`. On
`https://console-new.example.com`, add a cookie named `hearthrack_session` with that
value, path `/`, `Secure`, `HttpOnly`, `SameSite=Strict`, reload, then
**Passkeys → Add passkey**. This works because the session is a sealed token
that does not name a host. It is a bearer credential for the whole account:
never paste it anywhere.

## 7. Accounts that already hold a passkey and have no session: break-glass

**Precondition: step 4 has succeeded and an admin is signed in on the new
host.** This step only empties an account. Giving it a key again needs a link,
and a link needs that admin session. Without one, this step makes things worse:
it removes the account's old-host keys, and with them the rollback for that
account.

There is no in-product path for these accounts. With the node's own kubeconfig
(`system:masters`, the same break-glass identity as in
[deployment.md](deployment.md)), empty the account's credentials:

```bash
kubectl -n cluster-control get hearthusers   # find the account's name
kubectl -n cluster-control patch hearthuser <name> --subresource=status \
  --type=merge -p '{"status":{"credentials":null}}'
```

The HearthUser admission webhook matches `hearthusers`, not `hearthusers/status`,
and a merge patch on `credentials` leaves `status.passwordHash` untouched, so
this goes through for the last admin too.

Then the admin signed in on the new host chooses **New link** on that row and
passes the link on. The link is refused if the account also carries a
`status.passwordHash` (see the check in step 0). Emptying throws away the
account's old-host passkeys, and with them its way back if you roll back. Do
the owner's own account last, if at all: once a spare admin works on the new
host, the owner can also simply keep using that account.

## 8. Clean up, at the end and not before

Only after step 4 has succeeded, with a second admin session open, and once
everyone who needs access has a working new-host passkey:

1. In **Passkeys**, revoke the old-host keys (labelled, or the oldest
   `addedAt`). Revoking is refused only for an account's last key, and each
   account now has a new one.
2. Remove the old host from the Ingress and the certificate, then from DNS.
   The console's nginx sets HSTS for 30 days, without `includeSubDomains`. The
   ingress controller may add its own header, with a longer `max-age` or with
   `includeSubDomains` (ingress-nginx does by default on TLS hosts). Check what
   the old name actually sends before removing it:

   ```bash
   curl -sI https://console-old.example.com/ | grep -i strict-transport-security
   ```

   Two lines means both layers set it. Browsers keep the policy for the
   `max-age` they saw. That only matters if the old name, or a subdomain of it
   when `includeSubDomains` is present, is ever reused for plain HTTP.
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
   admin, if it enrolled only on the new host, is locked out of the old one.
   Leave it, or reset it with step 7 once an admin is signed in on the old
   host.

Rollback does nothing to an account whose credentials were emptied in step 7.
That account needs a fresh link from an admin signed in on whichever host is
live. If no admin can sign in on that host, there is no fresh link.

## If it goes wrong

| Symptom | Cause | Way out |
|---|---|---|
| Passkey sign-in fails on the new host right after the switch | Expected for every old passkey | Step 4 first, then steps 5 to 7 |
| The spare admin's link answers "invalid or has expired" | More than 24 hours old, or `hearthrack-auth-keys` changed | **New link** from the lifeline tab. Without one, roll back. |
| The link answers "already has a credential" | It was opened and a key enrolled before the switch, or the account carries a password hash | Step 6. Step 7 only if an admin is signed in on the new host and the account has no password hash |
| An enrolment link answers "already been used, or the account changed" | A key was enrolled with it, or the account was written since (a sign-in elsewhere, a role change) | Make a new one from the lifeline tab |
| An enrolment link points at the old host | It was made before the switch | Make it again after step 3 |
| Enrolment on the new host fails at once | `RP_ORIGIN` does not match the address bar exactly (scheme, host, port) | Fix the env and roll out again |
| Nobody can sign in anywhere, no lifeline tab | All of the above at once | Roll back: old passkeys work again on the old host. If rollback is impossible too (old host gone, or old keys emptied), **nothing in the product gets you back**: bootstrap is closed, no link can be minted, and step 7 does not help. That is why steps 7 and 8 wait for step 4 and a second session. |

## What remains fragile

The enrolment link (step 6) needs a live session on some host. An account with
a passkey and no session anywhere still has only step 7, which needs both
cluster-admin and an admin already signed in on the live host. Serving two
relying parties at once (`RP_ID` and `RP_ORIGIN` lists) would not remove that
on its own: a session still could not cross hosts.
