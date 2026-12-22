import { CheckCircle, Eject, LockSimple, LockSimpleOpen, X, XCircle } from '@phosphor-icons/react'

import { Meter } from '@/components/Primitives'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import type { ClusterNodeInfo } from '@/lib/frame-sdk'
import { useI18n } from '@/i18n/context'
import { fixed } from '@/i18n'

export function NodeBadges({ node }: { node: ClusterNodeInfo }) {
  const { t } = useI18n()
  return (
    <>
      {node.unschedulable && (
        <Badge variant="outline" className="font-mono text-warning border-current">
          {t('cn.cordonedBadge')}
        </Badge>
      )}
      <Badge variant="outline" className={`font-mono ${node.ready ? 'text-accent' : 'text-destructive'} border-current`}>
        {node.ready ? <CheckCircle className="mr-1" size={12} /> : <XCircle className="mr-1" size={12} />}
        {node.ready ? t('cn.ready') : t('cn.notReady')}
      </Badge>
    </>
  )
}

/** The cluster side of a Machines fiche. The writes and their dialogs belong to the caller. */
export function NodePanel({
  node,
  disabled,
  onCordon,
  onUncordon,
  onDrain,
  onClose,
}: {
  node: ClusterNodeInfo
  disabled: boolean
  onCordon: () => void
  onUncordon: () => void
  onDrain: () => void
  onClose: () => void
}) {
  const { t } = useI18n()
  const cpuPct = node.cpuCores ? ((node.cpuUsedCores ?? 0) / node.cpuCores) * 100 : 0
  const memPct = node.memGiB ? ((node.memUsedGiB ?? 0) / node.memGiB) * 100 : 0

  return (
    <Card>
      <CardHeader className="space-y-3">
        <CardTitle className="font-mono text-lg flex flex-wrap items-center gap-2">
          <span className="truncate">{node.name}</span>
          <NodeBadges node={node} />
          <Button variant="ghost" size="sm" className="ml-auto" onClick={onClose} aria-label={t('common.close')}>
            <X />
          </Button>
        </CardTitle>
        <p className="text-xs text-muted-foreground font-mono">
          {node.roles.join(', ')} · {node.kubeletVersion} · {node.os}
        </p>
        <div className="flex flex-wrap items-center gap-2">
          {node.unschedulable ? (
            <Button variant="outline" size="sm" className="font-mono gap-1.5" disabled={disabled} onClick={onUncordon}>
              <LockSimpleOpen />
              {t('cn.uncordon')}
            </Button>
          ) : (
            <Button variant="outline" size="sm" className="font-mono gap-1.5" disabled={disabled} onClick={onCordon}>
              <LockSimple />
              {t('cn.cordon')}
            </Button>
          )}
          <Button variant="outline" size="sm" className="font-mono gap-1.5" disabled={disabled} onClick={onDrain}>
            <Eject />
            {t('cn.drain')}
          </Button>
        </div>
      </CardHeader>
      <CardContent className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <Meter
          label={t('cn.cpu')}
          pct={cpuPct}
          detail={
            node.cpuUsedCores !== undefined
              ? t('cn.coresOf', { used: fixed(node.cpuUsedCores, 2), total: node.cpuCores })
              : t('cn.coresNoMetrics', { total: node.cpuCores })
          }
        />
        <Meter
          label={t('cn.memory')}
          pct={memPct}
          detail={
            node.memUsedGiB !== undefined
              ? `${fixed(node.memUsedGiB, 1)} / ${fixed(node.memGiB, 0)} GiB`
              : t('cn.gibNoMetrics', { total: fixed(node.memGiB, 0) })
          }
        />
      </CardContent>
    </Card>
  )
}
