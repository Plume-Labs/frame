import { useState } from 'react'
import { currentSession, loginWithPasskey, PasskeyCancelledError, RateLimitedError, type Session } from '@/lib/auth'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Fingerprint } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import type { Message, MessageKey } from '@/i18n'
import { LanguageSwitcher } from '@/components/LanguageSwitcher'
import { HearthrackMark, HearthrackWordmark } from '@/components/HearthrackMark'

/**
 * The gate the whole console sits behind. `App` renders this in place of
 * itself whenever `currentSession()` resolves `undefined`.
 *
 * One way in: "Sign in with a passkey", which drives `/auth/login/begin` +
 * `/auth/login/finish` (usernameless — no email field involved). That only
 * sets the `hearthrack_session` cookie; `currentSession()` is what turns it into
 * the bearer token the rest of the SDK reads, so it is called before
 * `onSignedIn`.
 *
 * There is no password form. authd does not serve password sign-in (a
 * password alone is a single factor), and offering one here would only be a
 * form that always fails. It comes back when authd ships password sign-in
 * together with a second factor (TOTP), not before — see
 * `TestPasswordLoginIsNotServed` in `internal/authd/server_test.go` and
 * `LoginView.test.ts`.
 *
 * A cancelled passkey prompt is handled distinctly: it is the user changing
 * their mind, not an error, so it clears silently instead of leaving a
 * message on screen. Any other failure is shown verbatim.
 */
// Messages are kept as keys and translated at render, so switching language
// while one is showing (the switcher sits right under it) updates it.
const NO_SESSION: Message = { key: 'login.noSession' }

export function LoginView({ onSignedIn }: { onSignedIn: (session: Session) => void }) {
  const { t, tm } = useI18n()
  const [error, setError] = useState<Message | string | undefined>(undefined)
  const [notice, setNotice] = useState<MessageKey | undefined>(undefined)
  const [passkeySubmitting, setPasskeySubmitting] = useState(false)

  async function handlePasskeySignIn() {
    setPasskeySubmitting(true)
    setError(undefined)
    setNotice(undefined)
    try {
      await loginWithPasskey()
      // loginWithPasskey only sets the httpOnly cookie; currentSession() is
      // what actually mints and publishes the bearer token the SDK reads.
      const session = await currentSession()
      if (!session) {
        setError(NO_SESSION)
        return
      }
      onSignedIn(session)
    } catch (err) {
      // A dismissed/cancelled prompt is not a failure worth alarming the
      // user over — leave the screen quiet so they can just try again.
      if (err instanceof PasskeyCancelledError) {
        // Not an error, but not silent either: the browser reports a key that
        // timed out or was not touched in time exactly like a dismissed
        // prompt (NotAllowedError), and a screen that quietly resets looks
        // like a crash. Say what happened so the retry is an obvious next step.
        setNotice('login.cancelled')
      } else if (err instanceof RateLimitedError) {
        setError({ key: 'login.rateLimited', params: { seconds: err.retryAfter } })
      } else {
        setError(err instanceof Error ? err.message : String(err))
      }
    } finally {
      setPasskeySubmitting(false)
    }
  }

  return (
    <div className="min-h-screen flex items-center justify-center bg-background p-4">
      <Card className="w-full max-w-sm">
        <CardHeader>
          <CardTitle className="text-2xl flex items-center gap-2.5">
            <HearthrackMark size={32} />
            <HearthrackWordmark />
          </CardTitle>
          <p className="text-xs text-muted-foreground">{t('login.subtitle')}</p>
        </CardHeader>
        <CardContent className="space-y-4">
          {error && (
            <p role="alert" className="text-xs text-destructive break-words">
              {typeof error === 'string' ? error : tm(error)}
            </p>
          )}
          {notice && (
            <p role="status" className="text-xs text-muted-foreground">
              {t(notice)}
            </p>
          )}
          <Button
            type="button"
            className="w-full gap-1.5"
            disabled={passkeySubmitting}
            onClick={() => void handlePasskeySignIn()}
            autoFocus
          >
            <Fingerprint />
            {passkeySubmitting ? t('login.waiting') : t('login.signIn')}
          </Button>
          <LanguageSwitcher className="mx-auto flex w-fit" />
        </CardContent>
      </Card>
    </div>
  )
}
