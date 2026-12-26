import { Fragment, useState } from 'react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { useListWindow } from '@/components/ListWindow'
import { useI18n } from '@/i18n/context'
import { STALE_LISTS_SECONDS, nodeUpdateRank, type NodeUpdateRow } from '@/lib/node-updates'
import { formatAge } from '@/lib/thresholds'

/** Pending package updates per node, read from Prometheus. Read only: nothing is installed from here. */
export function NodeUpdatesCard({ rows, prometheus }: { rows: NodeUpdateRow[]; prometheus: boolean }) {
  const { t } = useI18n()
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set())
  const list = useListWindow(rows, {
    label: 'updates.nodes.filter',
    text: (r) => [r.node, ...r.packages.map((p) => p.name)],
    rank: nodeUpdateRank,
  })
  const unknown = t('updates.nodes.unknownValue')
  const toggle = (node: string) =>
    setOpen((s) => {
      const next = new Set(s)
      if (!next.delete(node)) next.add(node)
      return next
    })
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t('updates.nodes.title')}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3 overflow-x-auto text-sm">
        <p className="text-muted-foreground">{t('updates.nodes.intro')}</p>
        {!prometheus && (
          <p role="alert" className="text-warning">
            {t('updates.nodes.noPrometheus')}
          </p>
        )}
        {list.filter}
        <table className="w-full">
          <thead>
            <tr className="text-left text-muted-foreground">
              <th className="py-1 pr-4">{t('updates.nodes.col.node')}</th>
              <th className="py-1 pr-4">{t('updates.nodes.col.state')}</th>
              <th className="py-1 pr-4">{t('updates.nodes.col.pending')}</th>
              <th className="py-1 pr-4">{t('updates.nodes.col.reboot')}</th>
              <th className="py-1 pr-4">{t('updates.nodes.col.held')}</th>
              <th className="py-1">{t('updates.nodes.col.lists')}</th>
            </tr>
          </thead>
          <tbody>
            {list.rows.map((r) => {
              const known = r.held !== null // the package list was read
              const isOpen = open.has(r.node)
              return (
                <Fragment key={r.node}>
                  <tr className="border-t border-border">
                    <td className="font-mono py-1 pr-4">
                      {r.packages.length > 0 ? (
                        <Button
                          variant="link"
                          size="sm"
                          className="h-auto p-0 font-mono"
                          aria-expanded={isOpen}
                          aria-label={t('updates.nodes.showPackages', { node: r.node })}
                          onClick={() => toggle(r.node)}
                        >
                          {r.node}
                        </Button>
                      ) : (
                        r.node
                      )}
                    </td>
                    <td className="py-1 pr-4">
                      <Badge variant={r.state === 'upToDate' ? 'outline' : 'secondary'} className={r.state === 'unknown' || r.state === 'reboot' || r.state === 'held' ? 'text-warning' : undefined}>
                        {r.state === 'unknown' ? t(`updates.nodes.unknown.${r.reason ?? 'noReading'}`) : t(`updates.nodes.${r.state}`)}
                      </Badge>
                    </td>
                    <td className="py-1 pr-4">
                      {known ? r.packages.length : unknown}
                      {r.security > 0 && <span className="text-destructive"> ({t('updates.nodes.security', { count: r.security })})</span>}
                    </td>
                    <td className={`py-1 pr-4 ${r.reboot ? 'text-warning' : ''}`}>
                      {r.reboot === null ? unknown : r.reboot ? t('updates.nodes.reboot.yes') : t('updates.nodes.reboot.no')}
                    </td>
                    <td className="font-mono py-1 pr-4">{r.held === null ? unknown : r.held.join(', ') || '0'}</td>
                    <td className={`py-1 ${r.listsAgeSeconds !== null && r.listsAgeSeconds > STALE_LISTS_SECONDS ? 'text-warning' : ''}`}>
                      {r.listsAgeSeconds === null ? unknown : formatAge(0, r.listsAgeSeconds * 1000)}
                    </td>
                  </tr>
                  {isOpen && (
                    <tr>
                      <td colSpan={6} className="pb-2 pl-4">
                        <ul className="space-y-0.5 font-mono text-xs">
                          {r.packages.map((p) => (
                            <li key={p.name}>
                              {p.name} {p.installed} → {p.candidate || unknown}
                              {p.security && <span className="text-destructive"> ({t('updates.nodes.securityOne')})</span>}
                            </li>
                          ))}
                        </ul>
                      </td>
                    </tr>
                  )}
                </Fragment>
              )
            })}
          </tbody>
        </table>
        {list.more}
      </CardContent>
    </Card>
  )
}
