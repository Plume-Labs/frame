import { FormEvent, useEffect, useState } from 'react'
import { enrolPasskey, PasskeyCancelledError, RateLimitedError } from '@/lib/auth'
import { createEnrolLink, listCredentials, revokeCredential, type CredentialSummary } from '@/lib/accounts'
import { toast } from 'sonner'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Copy, Fingerprint, LinkSimple, Plus, Trash } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'

/**
 * Where a signed-in user manages their passkeys.
 *
 * The list is the account's real one, read from `GET /auth/credentials` —
 * lot 0c added that route, and this component's previous "enrolled this
 * session" caveat was the visible shape of its absence. Revoking is refused
 * by authd (409) when it would leave the account with no way in,
 * so the last key cannot be removed by accident from here — but a revoke
 * still asks first, since even a non-last key is a working sign-in method
 * removed with no undo.
 */
export function PasskeysPanel() {
  const { t } = useI18n()
  const [label, setLabel] = useState('')
  const [enrolling, setEnrolling] = useState(false)
  const [error, setError] = useState<string | undefined>(undefined)
  const [keys, setKeys] = useState<CredentialSummary[]>([])
  const [pendingRevoke, setPendingRevoke] = useState<CredentialSummary | undefined>(undefined)
  const [enrolLink, setEnrolLink] = useState<string | undefined>(undefined)

  const refreshKeys = () => {
    listCredentials()
      .then((k) => {
        setKeys(k)
        setError(undefined)
      })
      .catch((err: unknown) => {
        // A failed read must not leave the previous list on screen under a
        // new error: that reads as "here are your keys" when it is actually
        // "the last read failed and this may be stale or wrong".
        setKeys([])
        setError(err instanceof Error ? err.message : String(err))
      })
  }

  useEffect(() => {
    refreshKeys()
  }, [])

  async function handleEnrol(e: FormEvent) {
    e.preventDefault()
    const trimmed = label.trim()
    if (!trimmed) return
    setEnrolling(true)
    setError(undefined)
    try {
      await enrolPasskey(trimmed)
      setLabel('')
      refreshKeys()
    } catch (err) {
      // A dismissed prompt is the user changing their mind, not a failure —
      // leave the form quiet so they can just try again.
      if (!(err instanceof PasskeyCancelledError)) {
        setError(
          err instanceof RateLimitedError
            ? t('login.rateLimited', { seconds: err.retryAfter })
            : err instanceof Error ? err.message : String(err),
        )
      }
    } finally {
      setEnrolling(false)
    }
  }

  // For a key on another address (the console moved, its old keys no longer
  // work there): authd returns a ten-minute, one-key link for this account.
  async function handleEnrolLink() {
    setError(undefined)
    try {
      setEnrolLink(await createEnrolLink())
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function copyEnrolLink() {
    if (!enrolLink) return
    try {
      await navigator.clipboard.writeText(enrolLink)
      toast.success(t('updates.prepare.copied'))
    } catch {
      toast.error(t('updates.prepare.copyFailed'))
    }
  }

  async function handleRevoke(id: string) {
    setError(undefined)
    try {
      await revokeCredential(id)
      refreshKeys()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  return (
    <>
    <section className="max-w-md space-y-4 rounded-lg border border-border p-4">
        <div className="space-y-1">
          <h2 className="flex items-center gap-2 text-base font-bold">
            <Fingerprint className="text-primary" aria-hidden="true" />
            {t('passkeys.title')}
          </h2>
          <p className="text-sm text-muted-foreground">{t('passkeys.intro')}</p>
        </div>

        <form className="space-y-3" onSubmit={handleEnrol}>
          <div className="space-y-1.5">
            <Label htmlFor="passkey-label">{t('passkeys.label')}</Label>
            <Input
              id="passkey-label"
              placeholder={t('passkeys.labelPlaceholder')}
              value={label}
              onChange={(e) => setLabel(e.target.value)}
              disabled={enrolling}
              required
            />
          </div>
          {error && (
            <p role="alert" className="text-xs text-destructive break-words">
              {error}
            </p>
          )}
          <Button type="submit" className="w-full gap-1.5" disabled={enrolling || !label.trim()}>
            <Plus />
            {enrolling ? t('passkeys.waiting') : t('passkeys.add')}
          </Button>
        </form>

        <div className="space-y-2 pt-2 border-t border-border">
          <Button variant="outline" className="w-full gap-1.5" onClick={() => void handleEnrolLink()}>
            <LinkSimple />
            {t('passkeys.linkAdd')}
          </Button>
          {enrolLink && (
            <>
              <p className="text-xs text-muted-foreground">{t('passkeys.linkHelp')}</p>
              <div className="flex items-start gap-2">
                <p className="flex-1 text-xs font-mono break-all rounded border border-border bg-secondary/30 p-2">
                  {enrolLink}
                </p>
                <Button
                  variant="ghost"
                  size="sm"
                  aria-label={t('updates.prepare.copy')}
                  title={t('updates.prepare.copy')}
                  onClick={() => void copyEnrolLink()}
                >
                  <Copy />
                </Button>
              </div>
            </>
          )}
        </div>

        <div className="space-y-1.5 pt-2 border-t border-border">
          <p className="text-xs uppercase tracking-widest text-muted-foreground">
            {t('passkeys.yours')}
          </p>
          {keys.length === 0 ? (
            <p className="text-xs text-muted-foreground">{t('passkeys.none')}</p>
          ) : (
            <ul className="space-y-1">
              {keys.map((key) => (
                <li
                  key={key.id}
                  className="flex items-center justify-between rounded border border-border bg-secondary/30 px-2 py-1.5 text-xs"
                >
                  <span className="truncate">{key.label || key.id}</span>
                  <Button
                    variant="ghost"
                    size="sm"
                    aria-label={t('passkeys.revokeKey', { name: key.label || key.id })}
                    title={t('passkeys.revokeKey', { name: key.label || key.id })}
                    onClick={() => setPendingRevoke(key)}
                  >
                    <Trash />
                  </Button>
                </li>
              ))}
            </ul>
          )}
        </div>

    </section>

    <AlertDialog open={!!pendingRevoke} onOpenChange={(next) => !next && setPendingRevoke(undefined)}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>
            {t('passkeys.revokeTitle', { name: pendingRevoke?.label || pendingRevoke?.id || '' })}
          </AlertDialogTitle>
          <AlertDialogDescription>
            {t('passkeys.revokeBody')}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{t('common.cancel')}</AlertDialogCancel>
          <AlertDialogAction
            onClick={() => {
              if (!pendingRevoke) return
              const id = pendingRevoke.id
              setPendingRevoke(undefined)
              void handleRevoke(id)
            }}
          >
            {t('passkeys.revoke')}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
    </>
  )
}
