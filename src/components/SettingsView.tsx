import { useState } from 'react'
import { toast } from 'sonner'
import {
  CONFIG_NAME,
  CONFIG_NAMESPACE,
  DEFAULT_CONFIG,
  type HearthrackConfig,
  type Integration,
  config,
  configStatus,
  saveConfig,
  isAppName,
  isAppNamespace,
  isGitopsUrl,
  isPrepareCommands,
  UPDATE_APPS_MAX,
  type UpdateApp,
  DEFAULT_EXPECTED,
  EXPECTED_MAX,
  expectedActivity,
  DEFAULT_DETECTION_SOURCE,
  type DetectionSource,
  detectionSource,
  isDetectionSource,
  securityConfigError,
  saveSecurity,
  type ExpectedActivity,
  sanitizeExpected,
} from '@/lib/hearthrack-config'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Label } from '@/components/ui/label'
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
import { FloppyDisk, ArrowCounterClockwise, Warning } from '@phosphor-icons/react'
import { useSession } from '@/hooks/useSession'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { INFERENCE_SERVICES } from '@/lib/inference-services'
import { PageHeader } from '@/components/Primitives'

type IntegrationKey = keyof HearthrackConfig['integrations']

/** Which screen each integration feeds, so a wrong value is traceable to what broke. */
const FEEDS: Record<IntegrationKey, MessageKey> = {
  cephOsd: 'settings.feeds.cephOsd',
  cephMon: 'settings.feeds.cephMon',
  alluxio: 'settings.feeds.alluxio',
  nodeExporter: 'settings.feeds.nodeExporter',
  dcgm: 'settings.feeds.dcgm',
  llamacpp: 'settings.feeds.llamacpp',
  llamacppVision: 'settings.feeds.llamacppVision',
  tei: 'settings.feeds.tei',
  whisper: 'settings.feeds.whisper',
  piper: 'settings.feeds.piper',
  tetragon: 'settings.feeds.tetragon',
  prometheus: 'settings.feeds.prometheus',
  alertmanager: 'settings.feeds.alertmanager',
  sandboxPods: 'settings.feeds.sandboxPods',
}

/** The integrations the Inference panel operates, which alone take a Deployment name. */
const DEPLOYMENT_KEYS: ReadonlySet<IntegrationKey> = new Set(INFERENCE_SERVICES.map((s) => s.key))

const NAMESPACE_HELP: Record<keyof HearthrackConfig['namespaces'], MessageKey> = {
  ceph: 'settings.ns.ceph',
  velero: 'settings.ns.velero',
  argo: 'settings.ns.argo',
  volcanoCommands: 'settings.ns.volcanoCommands',
  models: 'settings.ns.models',
}

/**
 * Edit the cluster wiring the UI uses. Everything here was compiled in until
 * it moved to a ConfigMap, so this screen is what makes Hearthrack portable to a
 * cluster whose components sit in different namespaces or answer on different
 * ports.
 */
export function SettingsView() {
  const { t } = useI18n()
  const [draft, setDraft] = useState<HearthrackConfig>(() => structuredClone(config()))
  const [saving, setSaving] = useState(false)
  const [resetOpen, setResetOpen] = useState(false)
  const status = configStatus()

  const updatesInvalid =
    (draft.updates.gitopsUrl.trim() !== '' && !isGitopsUrl(draft.updates.gitopsUrl)) ||
    (draft.updates.prepareCommands !== '' && !isPrepareCommands(draft.updates.prepareCommands)) ||
    draft.updates.apps.some((a, i) => appProblem(a, draft.updates.apps, i) !== null)
  const dirty = JSON.stringify(draft) !== JSON.stringify(config())

  function setIntegration(key: IntegrationKey, patch: Partial<Integration>) {
    setDraft((d) => ({
      ...d,
      integrations: { ...d.integrations, [key]: { ...d.integrations[key], ...patch } },
    }))
  }

  async function save() {
    setSaving(true)
    try {
      await saveConfig(draft)
      toast.success(t('settings.saved'), {
        description: t('settings.savedHint'),
      })
      setDraft(structuredClone(config()))
    } catch (e) {
      toast.error(t('settings.saveFailed'), {
        description: e instanceof Error ? e.message : String(e),
      })
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="space-y-6">
      <PageHeader
        actions={
          <>
            <Button
              variant="outline"
              size="sm"
              className="gap-1.5"
              onClick={() => setResetOpen(true)}
            >
              <ArrowCounterClockwise />
              {t('common.defaults')}
            </Button>
            <Button size="sm" className="gap-1.5" onClick={save} disabled={!dirty || saving || updatesInvalid}>
              <FloppyDisk />
              {saving ? t('common.saving') : t('common.save')}
            </Button>
          </>
        }
      >
        <CardContent className="space-y-3">
          <p className="text-sm text-muted-foreground">
            {t('settings.intro.before')}{' '}
            <span className="font-mono text-foreground">
              {CONFIG_NAMESPACE}/{CONFIG_NAME}
            </span>{' '}
            {t('settings.intro.after')}
          </p>
          <div className="flex flex-wrap items-center gap-2">
            <Badge
              variant="outline"
              className={`text-xs border-current ${
                status.source === 'configmap' ? 'text-accent' : 'text-warning'
              }`}
            >
              {status.source === 'configmap'
                ? t('settings.source.configmap')
                : status.error
                  ? t('settings.source.unreadable')
                  : t('settings.source.nothingSaved')}
            </Badge>
            {status.error && (
              <span className="text-xs text-warning flex items-center gap-1">
                <Warning size={12} />
                {status.error}
              </span>
            )}
            {dirty && (
              <Badge variant="outline" className="text-xs text-warning border-current">
                {t('settings.unsaved')}
              </Badge>
            )}
          </div>
        </CardContent>
      </PageHeader>

      <Card>
        <CardHeader>
          <CardTitle className="text-lg">{t('settings.podProxied')}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          {(Object.keys(draft.integrations) as IntegrationKey[]).map((key) => {
            const i = draft.integrations[key]
            return (
              <div key={key} className="rounded border border-border bg-secondary/30 p-3 space-y-2">
                <div className="flex items-baseline justify-between gap-2">
                  <span className="font-mono text-sm font-bold">{key}</span>
                  <span className="text-xs text-muted-foreground">{t(FEEDS[key])}</span>
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                  <Field
                    id={`${key}-ns`}
                    label={t('settings.namespace')}
                    value={i.namespace}
                    placeholder={key === 'sandboxPods' ? t('settings.allNamespaces') : undefined}
                    onChange={(v) => setIntegration(key, { namespace: v })}
                  />
                  <Field
                    id={`${key}-sel`}
                    label={t('settings.selector')}
                    value={i.selector}
                    onChange={(v) => setIntegration(key, { selector: v })}
                  />
                  {i.port !== undefined ? (
                    <Field
                      id={`${key}-port`}
                      label={t('settings.port')}
                      type="number"
                      value={String(i.port)}
                      onChange={(v) => setIntegration(key, { port: Number(v) || 0 })}
                    />
                  ) : (
                    <div className="space-y-1.5">
                      <Label className="text-xs text-muted-foreground">{t('settings.port')}</Label>
                      <p className="text-xs text-muted-foreground pt-2">
                        {t('settings.noProxy')}
                      </p>
                    </div>
                  )}
                </div>
                {DEPLOYMENT_KEYS.has(key) && (
                  <Field
                    id={`${key}-deploy`}
                    label={t('settings.deployment')}
                    hint={t('settings.deploymentHint')}
                    value={i.deployment ?? ''}
                    placeholder={t('settings.deploymentPlaceholder')}
                    onChange={(v) => setIntegration(key, { deployment: v || undefined })}
                  />
                )}
              </div>
            )
          })}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-lg">{t('settings.apiNamespaces')}</CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Field
            id="hearthrack-ns"
            label={t('settings.hearthrackCrs')}
            hint={t('settings.hearthrackCrsHint')}
            value={draft.hearthrackNamespace}
            onChange={(v) => setDraft((d) => ({ ...d, hearthrackNamespace: v }))}
          />
          <Field
            id="task-ns"
            label={t('settings.hearthTasks')}
            hint={t('settings.hearthTasksHint')}
            value={draft.taskNamespace}
            onChange={(v) => setDraft((d) => ({ ...d, taskNamespace: v }))}
          />
          {(Object.keys(draft.namespaces) as Array<keyof HearthrackConfig['namespaces']>).map((key) => (
            <Field
              key={key}
              id={`ns-${key}`}
              label={key}
              hint={t(NAMESPACE_HELP[key])}
              value={draft.namespaces[key]}
              onChange={(v) => setDraft((d) => ({ ...d, namespaces: { ...d.namespaces, [key]: v } }))}
            />
          ))}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-lg">{t('settings.nodeMetrics')}</CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Field
            id="net-devices"
            label={t('settings.netDevices')}
            hint={t('settings.netDevicesHint')}
            value={draft.network.devices.join(', ')}
            onChange={(v) =>
              setDraft((d) => ({
                ...d,
                network: { devices: v.split(',').map((s) => s.trim()).filter(Boolean) },
              }))
            }
          />
          <Field
            id="burst-mount"
            label={t('settings.burstMount')}
            hint={t('settings.burstMountHint')}
            value={draft.burstBuffer.mount}
            onChange={(v) => setDraft((d) => ({ ...d, burstBuffer: { mount: v } }))}
          />
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-lg">{t('settings.workloads')}</CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Field
            id="extra-operable-namespaces"
            label={t('settings.extraNs')}
            hint={t('settings.extraNsHint')}
            value={draft.workloads.extraOperableNamespaces.join(', ')}
            onChange={(v) =>
              setDraft((d) => ({
                ...d,
                workloads: {
                  extraOperableNamespaces: v.split(',').map((s) => s.trim()).filter(Boolean),
                },
              }))
            }
          />
        </CardContent>
      </Card>

      <SecurityCard />

      <Card>
        <CardHeader>
          <CardTitle className="text-lg">{t('settings.updates')}</CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-1 gap-4">
          <Field
            id="updates-gitops-url"
            label={t('settings.gitopsUrl')}
            hint={t('settings.gitopsUrlHint')}
            placeholder="https://github.com/your-org/your-gitops-repo"
            value={draft.updates.gitopsUrl}
            invalid={draft.updates.gitopsUrl.trim() !== '' && !isGitopsUrl(draft.updates.gitopsUrl)}
            onChange={(v) => setDraft((d) => ({ ...d, updates: { ...d.updates, gitopsUrl: v } }))}
          />
          {draft.updates.gitopsUrl.trim() !== '' && !isGitopsUrl(draft.updates.gitopsUrl) && (
            <p role="alert" className="text-xs text-destructive">{t('settings.gitopsUrlInvalid')}</p>
          )}
          <div className="space-y-1.5">
            <Label htmlFor="updates-prepare-commands" className="text-xs text-muted-foreground">
              {t('settings.prepareCommands')}
            </Label>
            <Textarea
              id="updates-prepare-commands"
              rows={6}
              value={draft.updates.prepareCommands}
              placeholder={'git -C ~/gitops checkout -b hearthrack-{sha}\n# bump image tags from {current} to {sha}\n'}
              onChange={(e) => setDraft((d) => ({ ...d, updates: { ...d.updates, prepareCommands: e.target.value } }))}
              aria-invalid={draft.updates.prepareCommands !== '' && !isPrepareCommands(draft.updates.prepareCommands)}
              className="font-mono text-xs"
            />
            <p className="text-xs text-muted-foreground">{t('settings.prepareCommandsHint')}</p>
            {draft.updates.prepareCommands !== '' && !isPrepareCommands(draft.updates.prepareCommands) && (
              <p role="alert" className="text-xs text-destructive">{t('settings.prepareCommandsInvalid')}</p>
            )}
          </div>
          <div className="space-y-3">
            <div className="flex items-center justify-between gap-2">
              <p className="text-xs text-muted-foreground">{t('settings.apps')}</p>
              <Button
                size="sm"
                variant="outline"
                className="font-mono"
                disabled={draft.updates.apps.length >= UPDATE_APPS_MAX}
                onClick={() =>
                  setDraft((d) => ({
                    ...d,
                    updates: { ...d.updates, apps: [...d.updates.apps, { name: '', namespace: '', prepareCommands: '', gitopsUrl: '' }] },
                  }))
                }
              >
                {t('settings.appsAdd')}
              </Button>
            </div>
            <p className="text-xs text-muted-foreground">{t('settings.appsHint')}</p>
            {draft.updates.apps.map((a, i) => {
              const problem = appProblem(a, draft.updates.apps, i)
              const set = (patch: Partial<UpdateApp>) =>
                setDraft((d) => ({
                  ...d,
                  updates: { ...d.updates, apps: d.updates.apps.map((x, j) => (j === i ? { ...x, ...patch } : x)) },
                }))
              return (
                <div key={i} className="space-y-3 rounded-md border border-border p-3">
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <Field id={`app-name-${i}`} label={t('settings.appName')} value={a.name} onChange={(v) => set({ name: v })} invalid={a.name !== '' && !isAppName(a.name)} />
                    <Field id={`app-ns-${i}`} label={t('settings.appNamespace')} value={a.namespace} onChange={(v) => set({ namespace: v })} invalid={a.namespace !== '' && !isAppNamespace(a.namespace)} />
                  </div>
                  <Field id={`app-gitops-${i}`} label={t('settings.gitopsUrl')} value={a.gitopsUrl} onChange={(v) => set({ gitopsUrl: v })} invalid={a.gitopsUrl.trim() !== '' && !isGitopsUrl(a.gitopsUrl)} />
                  <div className="space-y-1.5">
                    <Label htmlFor={`app-cmd-${i}`} className="text-xs text-muted-foreground">
                      {t('settings.prepareCommands')}
                    </Label>
                    <Textarea
                      id={`app-cmd-${i}`}
                      rows={5}
                      value={a.prepareCommands}
                      onChange={(e) => set({ prepareCommands: e.target.value })}
                      aria-invalid={a.prepareCommands !== '' && !isPrepareCommands(a.prepareCommands)}
                      className="font-mono text-xs"
                    />
                  </div>
                  {problem && (
                    <p role="alert" className="text-xs text-destructive">
                      {t(problem)}
                    </p>
                  )}
                  <Button
                    size="sm"
                    variant="outline"
                    className="font-mono"
                    onClick={() => setDraft((d) => ({ ...d, updates: { ...d.updates, apps: d.updates.apps.filter((_, j) => j !== i) } }))}
                  >
                    {t('settings.appRemove')}
                  </Button>
                </div>
              )
            })}
          </div>
        </CardContent>
      </Card>

      <AlertDialog open={resetOpen} onOpenChange={setResetOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t('settings.restoreTitle')}</AlertDialogTitle>
            <AlertDialogDescription>
              {t('settings.restoreBody')}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t('common.cancel')}</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                setDraft(structuredClone(DEFAULT_CONFIG))
                setResetOpen(false)
              }}
            >
              {t('common.restore')}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}

/** Where the Security screen reads, and what it folds. Saved apart from the rest: only an admin may write it. */
function SecurityCard() {
  const { t } = useI18n()
  const { admin } = useSession()
  const [list, setList] = useState<ExpectedActivity[]>(() => structuredClone(expectedActivity()))
  const [saving, setSaving] = useState(false)
  const [from, setFrom] = useState<DetectionSource>(detectionSource)
  const invalid = !isDetectionSource(from) || list.some((e) => sanitizeExpected([e]).length === 0)
  const dirty = JSON.stringify([list, from]) !== JSON.stringify([expectedActivity(), detectionSource()])

  async function save() {
    setSaving(true)
    try {
      await saveSecurity(list, from)
      setList(structuredClone(expectedActivity()))
      toast.success(t('settings.saved'), { description: t('settings.savedHint') })
    } catch (e) {
      toast.error(t('settings.saveFailed'), { description: e instanceof Error ? e.message : String(e) })
    } finally {
      setSaving(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-lg">{t('settings.expected')}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <div className="flex items-center justify-between gap-2">
          <p className="text-xs text-muted-foreground">{t('settings.expectedHint')}</p>
          {admin && (
            <div className="flex shrink-0 gap-2">
              <Button
                size="sm"
                variant="outline"
                className="font-mono"
                disabled={list.length >= EXPECTED_MAX}
                onClick={() => setList((list) => [...list, { rules: [], namespaces: [], users: [], reason: '' }])}
              >
                {t('settings.expectedAdd')}
              </Button>
              <Button size="sm" variant="outline" onClick={() => { setList(structuredClone(DEFAULT_EXPECTED)); setFrom(DEFAULT_DETECTION_SOURCE) }}>
                {t('common.defaults')}
              </Button>
              <Button size="sm" onClick={save} disabled={!dirty || saving || invalid}>
                {saving ? t('common.saving') : t('common.save')}
              </Button>
            </div>
          )}
        </div>
        {!admin && <p className="text-xs text-muted-foreground">{t('settings.expectedAdminOnly')}</p>}
        {securityConfigError() && (
          <p role="alert" className="text-xs text-warning">{t('settings.expectedUnread', { error: securityConfigError() ?? '' })}</p>
        )}
        <fieldset disabled={!admin} className="space-y-3">
        <div className="rounded border border-border bg-secondary/30 p-3 space-y-2">
          <div className="flex items-baseline justify-between gap-2">
            <span className="font-mono text-sm font-bold">falcosidekick</span>
            <span className="text-xs text-muted-foreground">{t('settings.feeds.falcosidekick')}</span>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <Field id="falcosidekick-ns" label={t('settings.namespace')} value={from.namespace} onChange={(v) => setFrom({ ...from, namespace: v })} />
            <Field id="falcosidekick-sel" label={t('settings.selector')} value={from.selector} onChange={(v) => setFrom({ ...from, selector: v })} />
            <Field id="falcosidekick-port" label={t('settings.port')} type="number" value={String(from.port)} onChange={(v) => setFrom({ ...from, port: Number(v) || 0 })} />
          </div>
          {!isDetectionSource(from) && (
            <p role="alert" className="text-xs text-destructive">{t('settings.falcoInvalid')}</p>
          )}
        </div>
        {list.map((e, i) => {
          const set = (patch: Partial<ExpectedActivity>) => setList((list) => list.map((x, j) => (j === i ? { ...x, ...patch } : x)))
          return (
            <div key={i} className="space-y-3 rounded-md border border-border p-3">
              {/* Split and joined untouched so a comma can be typed; the loader trims. */}
              <Field id={`expected-rules-${i}`} label={t('settings.expectedRules')} value={e.rules.join(',')} onChange={(v) => set({ rules: v.split(',') })} />
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <Field id={`expected-ns-${i}`} label={t('settings.expectedNamespaces')} value={e.namespaces.join(',')} onChange={(v) => set({ namespaces: v.split(',') })} />
                <Field id={`expected-users-${i}`} label={t('settings.expectedUsers')} value={e.users.join(',')} onChange={(v) => set({ users: v.split(',') })} />
              </div>
              <Field id={`expected-reason-${i}`} label={t('settings.expectedReason')} value={t(e.reason as MessageKey)} onChange={(v) => set({ reason: v })} />
              {sanitizeExpected([e]).length === 0 && (
                <p role="alert" className="text-xs text-destructive">{t('settings.expectedInvalid')}</p>
              )}
              <Button size="sm" variant="outline" className="font-mono" onClick={() => setList((list) => list.filter((_, j) => j !== i))}>
                {t('settings.expectedRemove')}
              </Button>
            </div>
          )
        })}
        </fieldset>
      </CardContent>
    </Card>
  )
}

/** Why an extra application would not be kept, or null when it would. */
function appProblem(a: UpdateApp, all: UpdateApp[], index: number): MessageKey | null {
  if (!isAppName(a.name)) return 'settings.appBadName'
  if (!isAppNamespace(a.namespace)) return 'settings.appBadNamespace'
  if (all.some((o, j) => j < index && o.namespace === a.namespace)) return 'settings.appDuplicate'
  if (!isPrepareCommands(a.prepareCommands)) return 'settings.prepareCommandsInvalid'
  if (a.gitopsUrl.trim() !== '' && !isGitopsUrl(a.gitopsUrl)) return 'settings.gitopsUrlInvalid'
  return null
}

function Field({
  id,
  label,
  value,
  hint,
  type,
  placeholder,
  invalid,
  onChange,
}: {
  id: string
  label: string
  value: string
  hint?: string
  type?: string
  placeholder?: string
  invalid?: boolean
  onChange: (v: string) => void
}) {
  return (
    <div className="space-y-1.5">
      <Label htmlFor={id} className="text-xs text-muted-foreground">
        {label}
      </Label>
      <Input
        id={id}
        type={type}
        value={value}
        placeholder={placeholder}
        aria-invalid={invalid || undefined}
        onChange={(e) => onChange(e.target.value)}
        className="font-mono text-xs"
      />
      {hint && <p className="text-xs text-muted-foreground">{hint}</p>}
    </div>
  )
}
