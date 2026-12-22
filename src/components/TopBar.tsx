import { OperationsTray } from '@/components/OperationsTray'
import { StatusPill } from '@/components/StatusPill'
import { UserMenu } from '@/components/UserMenu'
import { SidebarTrigger } from '@/components/ui/sidebar'
import { useFindingSources } from '@/hooks/useFindingSources'

/** The header of every screen: its title, the cluster's state, what is running, who you are. */
export function TopBar({
  title,
  description,
  onPasskeys,
  onSignOut,
}: {
  title: string
  description: string
  onPasskeys: () => void
  onSignOut: () => void
}) {
  // One read for both: the pill and the tray say the same thing, and nothing is fetched twice.
  const sources = useFindingSources(true)
  return (
    <header className="sticky top-0 z-10 border-b border-border bg-background/95 backdrop-blur supports-[backdrop-filter]:bg-background/80">
      <div className="flex items-center gap-2 sm:gap-3 px-4 sm:px-6 py-3">
        <SidebarTrigger className="shrink-0" />
        <div className="min-w-0 flex-1">
          <h1 className="font-mono text-lg font-bold text-primary leading-tight truncate">{title}</h1>
          <p className="text-xs text-muted-foreground leading-tight truncate">{description}</p>
        </div>
        <StatusPill sources={sources} />
        <OperationsTray sources={sources} />
        <UserMenu onPasskeys={onPasskeys} onSignOut={onSignOut} />
      </div>
    </header>
  )
}
