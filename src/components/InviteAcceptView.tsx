import { useState } from 'react'
import { acceptEnrolLink, acceptInvitation } from '@/lib/accounts'
import { currentSession, enrolPasskey, PasskeyCancelledError, RateLimitedError, type Session } from '@/lib/auth'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Cpu, Fingerprint } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import { LanguageSwitcher } from '@/components/LanguageSwitcher'

/**
 * Where an invitation is spent.
 *
 * The link's token buys one thing: a fifteen-minute session whose only use is
 * enrolling a key. So this screen does the two steps in one gesture — accept,
 * then immediately run the WebAuthn ceremony — rather than dropping the
 * invitee at a login screen they have no credential for.
 *
 * That enrolment cookie is also why `currentSession()` almost never resolves
 * here: it is scoped to the two WebAuthn enrolment routes only, so
 * `/auth/token` — the route `currentSession()` calls — answers 401 for it,
 * the same as if there were no session at all. So the *expected* ending,
 * every time, is `finished` with no session: the invitee holds a working
 * passkey and needs one ordinary sign-in to use it, not a redirect into a
 * console that would just 401. That branch is a success, not an error, and
 * is styled as one — see the `finished` render below.
 *
 * Once the key exists the invitation is dead by construction (authd refuses
 * it the moment the account holds a credential), which is why the URL is
 * rewritten the moment enrolment succeeds, whichever branch follows: a
 * reload of /invite#token=… would otherwise meet a 410 and read as a bug.
 *
 * `kind="enrol-link"` is for a link an existing user made for their own
 * account (`/enrol#token=…`, see `createEnrolLink`). It takes two gestures,
 * not one: accept first, which tells the holder whose account the key will
 * join, then the ceremony. A link someone else made enrols a key into *their*
 * account, so the holder must read that before touching their authenticator.
 */
export function InviteAcceptView({
  token,
  kind = 'invite',
  onEnrolled,
  onFinished,
}: {
  token: string
  kind?: 'invite' | 'enrol-link'
  onEnrolled: (session: Session) => void
  /** Called once the invitee is done here and should see the sign-in screen. */
  onFinished: () => void
}) {
  const { t } = useI18n()
  const [label, setLabel] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | undefined>(undefined)
  const [finished, setFinished] = useState(false)
  // enrol-link only: the account the accepted link is for.
  const [account, setAccount] = useState<string | undefined>(undefined)

  /**
   * Leave this screen for the sign-in gate, clearing the URL on the way out.
   *
   * Both exits go through here, not just the one after a successful
   * enrolment. The success path already rewrote the URL before rendering the
   * `finished` branch, but the *error* branch offers the same "Go to sign in"
   * button and used to call `onFinished` bare — so taking that exit left
   * `#token=` in the address bar and in history, and a reload re-entered the
   * invitation screen instead of the login gate. That is the branch a person
   * actually meets when a link is spent or expired, which is exactly when
   * the stale URL is most misleading.
   *
   * Calling `replaceState` twice on the success path is harmless: it is
   * idempotent, and the alternative is two callers that have to remember.
   */
  function leave() {
    globalThis.history.replaceState({}, '', '/')
    onFinished()
  }

  function failed(err: unknown) {
    if (!(err instanceof PasskeyCancelledError)) {
      setError(
        err instanceof RateLimitedError
          ? t('login.rateLimited', { seconds: err.retryAfter })
          : err instanceof Error ? err.message : String(err),
      )
    }
  }

  async function handleOpenLink() {
    setBusy(true)
    setError(undefined)
    try {
      setAccount(await acceptEnrolLink(token))
    } catch (err) {
      failed(err)
    } finally {
      setBusy(false)
    }
  }

  async function handleAccept() {
    setBusy(true)
    setError(undefined)
    try {
      if (kind === 'invite') await acceptInvitation(token)
      await enrolPasskey(label.trim() || 'Passkey')
      // The invitation is spent the instant enrolment succeeds, regardless
      // of what currentSession() below finds — rewriting the URL here,
      // rather than only in the has-a-session branch, is what keeps a reload
      // from meeting a 410.
      globalThis.history.replaceState({}, '', '/')
      const session = await currentSession()
      if (session) {
        onEnrolled(session)
      } else {
        // The designed ending (see the module doc): say what happened and
        // what to do next, not an error banner for a path that isn't one.
        setFinished(true)
      }
    } catch (err) {
      failed(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="min-h-screen flex items-center justify-center bg-background p-4">
      <Card className="w-full max-w-sm">
        <CardHeader>
          <CardTitle className="text-xl flex items-center gap-2">
            <Cpu className="text-primary" weight="bold" />
            HEARTHRACK
          </CardTitle>
          {!finished && (
            <p className="text-xs text-muted-foreground">
              {t(kind === 'enrol-link' ? 'enrolLink.subtitle' : 'invite.subtitle')}
            </p>
          )}
        </CardHeader>
        <CardContent className="space-y-3">
          {finished ? (
            <>
              <p className="text-sm">
                {t(kind === 'enrol-link' ? 'enrolLink.done' : 'invite.done')}
              </p>
              <Button className="w-full" onClick={leave}>
                {t('invite.goToSignIn')}
              </Button>
            </>
          ) : kind === 'enrol-link' && !account ? (
            <>
              {error && (
                <p role="alert" className="text-xs text-destructive break-words">
                  {error}
                </p>
              )}
              <Button className="w-full" disabled={busy} onClick={() => void handleOpenLink()}>
                {t('enrolLink.open')}
              </Button>
              {error && (
                <Button variant="outline" className="w-full" onClick={leave}>
                  {t('invite.goToSignIn')}
                </Button>
              )}
            </>
          ) : (
            <>
              {account && (
                <p className="text-sm" data-testid="enrol-link-account">
                  {t('enrolLink.account', { email: account })}
                </p>
              )}
              <div className="space-y-1.5">
                <Label htmlFor="invite-key-label">{t('invite.nameKey')}</Label>
                <Input
                  id="invite-key-label"
                  placeholder={t('passkeys.labelPlaceholder')}
                  value={label}
                  onChange={(e) => setLabel(e.target.value)}
                  disabled={busy}
                  autoFocus
                />
              </div>
              {error && (
                <p role="alert" className="text-xs text-destructive break-words">
                  {error}
                </p>
              )}
              <Button className="w-full gap-1.5" disabled={busy} onClick={() => void handleAccept()}>
                <Fingerprint />
                {busy ? t('passkeys.waiting') : t('invite.enrol')}
              </Button>
              {error && (
                // A failure here is not always retryable — a spent or expired
                // link answers the same way every time (see the module doc)
                // — so this screen must not be a dead end the way `finished`
                // used to be before it. Same exit, offered alongside the
                // retry rather than instead of it, since some failures (a
                // dropped connection, a cancelled ceremony that got treated
                // as an error) genuinely are worth trying again first.
                <Button variant="outline" className="w-full" onClick={leave}>
                  {t('invite.goToSignIn')}
                </Button>
              )}
            </>
          )}
          <LanguageSwitcher className="mx-auto flex w-fit" />
        </CardContent>
      </Card>
    </div>
  )
}
