import { Fingerprint, SignOut, UserCircle } from '@phosphor-icons/react'
import { LanguageSwitcher } from '@/components/LanguageSwitcher'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { useSession } from '@/hooks/useSession'
import { useI18n } from '@/i18n/context'

/** Who is signed in, and what is theirs: passkeys, language, sign-out. */
export function UserMenu({ onPasskeys, onSignOut }: { onPasskeys: () => void; onSignOut: () => void }) {
  const { t } = useI18n()
  const { identity } = useSession()

  return (
    <Sheet>
      <SheetTrigger asChild>
        <Button variant="ghost" size="icon" aria-label={t('shell.user.menu')} title={identity?.email}>
          <UserCircle size={20} aria-hidden="true" />
        </Button>
      </SheetTrigger>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t('shell.user.menu')}</SheetTitle>
          <SheetDescription className="break-all">{identity?.email ?? t('shell.user.unknown')}</SheetDescription>
        </SheetHeader>
        <div className="flex flex-col items-start gap-3 px-4">
          {/* The menu stays open: the passkeys dialog opens above it. */}
          <Button variant="ghost" onClick={onPasskeys}>
            <Fingerprint aria-hidden="true" />
            {t('sidebar.passkeys')}
          </Button>
          <LanguageSwitcher />
          <Button variant="ghost" onClick={onSignOut}>
            <SignOut aria-hidden="true" />
            {t('sidebar.signOut')}
          </Button>
        </div>
      </SheetContent>
    </Sheet>
  )
}
