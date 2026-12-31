import type { AttentionItem, AttentionSeverity } from '@/lib/storage-attention'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { WarningCircle, CheckCircle } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'

const DOT: Record<AttentionSeverity, string> = {
  critical: 'bg-destructive',
  warning: 'bg-warning',
  info: 'bg-muted-foreground',
}

const TEXT: Record<AttentionSeverity, string> = {
  critical: 'text-destructive',
  warning: 'text-warning',
  info: 'text-muted-foreground',
}

function Items({ items }: { items: AttentionItem[] }) {
  const { tm } = useI18n()
  return (
    <ul className="space-y-1 text-xs">
      {items.map((i, n) => (
        <li key={`${i.code}-${n}`} className={`flex items-start gap-2 ${TEXT[i.severity]}`}>
          <span className={`mt-1.5 h-2 w-2 shrink-0 rounded-full ${DOT[i.severity]}`} />
          <span>{typeof i.text === 'string' ? i.text : tm(i.text)}</span>
        </li>
      ))}
    </ul>
  )
}

/** The "À traiter" list, worst first, then what is only worth knowing: listed, not counted. */
export function AttentionBanner({ items }: { items: AttentionItem[] }) {
  const { t } = useI18n()
  const actions = items.filter((i) => i.severity !== 'info')
  const infos = items.filter((i) => i.severity === 'info')
  return (
    <Card className={items.some((i) => i.severity === 'critical') ? 'border-destructive' : undefined}>
      <CardHeader>
        <CardTitle className="text-base flex items-center gap-2">
          {actions.length === 0 ? <CheckCircle className="text-accent" /> : <WarningCircle className="text-warning" />}
          {t('sa.title')} {actions.length > 0 && <span className="text-muted-foreground text-xs">({actions.length})</span>}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        {actions.length > 0 ? (
          <Items items={actions} />
        ) : (
          <p className="text-xs text-muted-foreground">{t(infos.length === 0 ? 'sa.empty' : 'sa.noAction')}</p>
        )}
        {infos.length > 0 && (
          <div className="space-y-1">
            <h4 className="text-xs font-medium text-muted-foreground">{t('sa.info', { count: infos.length })}</h4>
            <Items items={infos} />
          </div>
        )}
      </CardContent>
    </Card>
  )
}
