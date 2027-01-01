import { useState } from 'react'
import { toast } from 'sonner'
import { ResourceQuota, ServiceClass, ServiceClassSummary, createHearthrackClient, hearthrackListPath } from '@/lib/hearthrack-sdk'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates } from '@/components/LiveStates'
import { PencilSimple } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import { richText } from '@/i18n/rich'
import { PageHeader } from '@/components/Primitives'

const hearthrack = createHearthrackClient()

type Data = { classes: ServiceClassSummary[]; quotas: ResourceQuota[] }

const CLASS_TONE: Record<string, string> = {
  HIGH: 'text-destructive',
  MEDIUM: 'text-warning',
  LOW: 'text-accent',
}

function EditQuotaDialog({
  serviceClass,
  quota,
  onSaved,
  stale,
}: {
  serviceClass: ServiceClass
  quota?: ResourceQuota
  onSaved: () => void
  stale: boolean
}) {
  const { t } = useI18n()
  const [open, setOpen] = useState(false)
  const [saving, setSaving] = useState(false)
  const [maxCPU, setMaxCPU] = useState(quota?.maxCPU ?? '')
  const [maxMemory, setMaxMemory] = useState(quota?.maxMemory ?? '')
  const [maxGPUs, setMaxGPUs] = useState(String(quota?.maxGPUs ?? 0))

  // Seeded on each opening: the card outlives a reload, so the quota may have moved.
  function onOpenChange(next: boolean) {
    if (next) {
      setMaxCPU(quota?.maxCPU ?? '')
      setMaxMemory(quota?.maxMemory ?? '')
      setMaxGPUs(String(quota?.maxGPUs ?? 0))
    }
    setOpen(next)
  }

  async function submit() {
    setSaving(true)
    try {
      await hearthrack.resources.setQuota(quota?.namespace ?? 'default', {
        serviceClass,
        maxCPU,
        maxMemory,
        maxGPUs: Number(maxGPUs) || 0,
      })
      toast.success(t('sc.updated', { cls: serviceClass }))
      setOpen(false)
      onSaved()
    } catch (e) {
      toast.error(t('sc.updateFailed', { cls: serviceClass }), { description: e instanceof Error ? e.message : String(e) })
    } finally {
      setSaving(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogTrigger asChild>
        <Button variant="outline" size="sm" className="gap-1.5 w-full" disabled={stale}>
          <PencilSimple />
          {t('sc.edit')}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t('sc.dialogTitle', { cls: serviceClass })}</DialogTitle>
          <DialogDescription>{t('sc.dialogDesc')}</DialogDescription>
        </DialogHeader>
        <div className="space-y-4">
          <div className="space-y-1.5">
            <Label htmlFor={`${serviceClass}-cpu`}>{t('sc.maxCpu')}</Label>
            <Input id={`${serviceClass}-cpu`} value={maxCPU} onChange={(e) => setMaxCPU(e.target.value)} placeholder="16" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor={`${serviceClass}-mem`}>{t('sc.maxMemory')}</Label>
            <Input id={`${serviceClass}-mem`} value={maxMemory} onChange={(e) => setMaxMemory(e.target.value)} placeholder="64Gi" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor={`${serviceClass}-gpu`}>{t('sc.maxGpus')}</Label>
            <Input id={`${serviceClass}-gpu`} type="number" value={maxGPUs} onChange={(e) => setMaxGPUs(e.target.value)} />
          </div>
        </div>
        <DialogFooter>
          <Button onClick={submit} disabled={saving || stale}>
            {saving ? t('common.saving') : t('common.save')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function ServiceClassesView() {
  const { t } = useI18n()
  const { state, reload } = useLiveResource<Data>(
    async () => {
      const [classes, quotas] = await Promise.all([
        hearthrack.resources.listServiceClasses(),
        hearthrack.resources.listQuotas(),
      ])
      return { classes: classes.items, quotas: quotas.items }
    },
    [],
    [hearthrackListPath('hearthnodes'), hearthrackListPath('hearthresourcequotas')],
  )

  const data = state.phase === 'ready' ? state.data : null

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload}>
        <CardContent>
          <p className="text-sm text-muted-foreground">
            {richText(t('sc.desc'), {
              node: <span className="font-mono">HearthNode</span>,
              quota: <span className="font-mono">HearthResourceQuota</span>,
            })}
          </p>
        </CardContent>
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('sc.empty')} technical="HearthNode, HearthResourceQuota" />

      {data && (
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
          {data.classes.map((c) => {
            const quota = data.quotas.find((q) => q.serviceClass === c.serviceClass)
            return (
              <Card key={c.serviceClass}>
                <CardHeader>
                  <CardTitle className={`text-lg ${CLASS_TONE[c.serviceClass]}`}>
                    {c.serviceClass}
                  </CardTitle>
                </CardHeader>
                <CardContent className="space-y-2 text-xs">
                  <Row label={t('sc.nodes')} value={`${c.nodeCount}`} />
                  <Row label={t('sc.gpus')} value={`${c.totalGPUs}`} />
                  {quota && (
                    <>
                      <Row label={t('sc.maxCpu')} value={quota.maxCPU} />
                      <Row label={t('sc.maxMemory')} value={quota.maxMemory} />
                      <Row label={t('sc.maxGpus')} value={`${quota.maxGPUs}`} />
                    </>
                  )}
                  <div className="pt-2">
                    <EditQuotaDialog serviceClass={c.serviceClass} quota={quota} onSaved={reload} stale={isStaleRead(state)} />
                  </div>
                </CardContent>
              </Card>
            )
          })}
        </div>
      )}
    </div>
  )
}

function Row({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex items-center justify-between">
      <span className="text-muted-foreground">{label}</span>
      <Badge variant="outline" className="text-xs">
        {value}
      </Badge>
    </div>
  )
}
