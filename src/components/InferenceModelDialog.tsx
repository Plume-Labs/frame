import { useEffect, useRef, useState, type ReactNode } from 'react'
import { ArrowLeft } from '@phosphor-icons/react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { createFrameClient, type InferenceServiceView } from '@/lib/frame-sdk'
import {
  ChangeError,
  formatAmount,
  LIMITS,
  parameterPatch,
  progressOf,
  runningParameters,
  submitChange,
  tunedParameters,
  tuningOf,
  verdictOf,
  type CatalogModel,
  type InferenceInstanceCR,
  type Room,
  type Tuning,
  type Verdict,
} from '@/lib/inference-manager'
import { formatDuration } from '@/lib/inference-services'

const frame = createFrameClient()
const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))

/** Tunes the model an instance runs: the whole screen on a phone. */
export function InferenceModelDialog({
  instance,
  view,
  catalog,
  room,
  onClose,
}: {
  instance: InferenceInstanceCR
  view: InferenceServiceView
  catalog: CatalogModel[]
  room: Room
  onClose: () => void
}) {
  const [base] = useState(() => runningParameters(instance))
  const model = catalog.find((m) => m.name === base.model)
  const [applying, setApplying] = useState<Record<string, string>>()
  const name = base.model === runningParameters(instance).model ? (view.model ?? base.model) : base.model

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent
        aria-describedby={undefined}
        className="flex h-dvh max-h-dvh max-w-none flex-col gap-0 rounded-none border-0 p-0 sm:h-auto sm:max-h-[92dvh] sm:max-w-[600px] sm:rounded-xl sm:border"
      >
        {applying ? (
          <ApplyStep instance={instance} params={applying} name={name} onClose={onClose} />
        ) : (
          <SettingsStep
            title={name}
            instance={instance}
            view={view}
            base={base}
            model={model}
            room={room}
            onApply={setApplying}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

function Top({ title, onBack }: { title: string; onBack?: () => void }) {
  const { t } = useI18n()
  return (
    <div className="flex min-h-14 items-center gap-2 border-b py-2 pl-4 pr-14">
      {onBack && (
        <Button variant="outline" size="icon" className="size-11" aria-label={t('mgr.back')} onClick={onBack}>
          <ArrowLeft />
        </Button>
      )}
      <DialogTitle className="min-w-0 text-[1.06rem] leading-snug [overflow-wrap:anywhere]">{title}</DialogTitle>
    </div>
  )
}

function Middle({ children }: { children: ReactNode }) {
  return <div className="min-h-0 flex-1 overflow-y-auto px-4 py-[18px]">{children}</div>
}

function Foot({ children }: { children: ReactNode }) {
  return <div className="border-t bg-card px-4 pb-[calc(14px+env(safe-area-inset-bottom))] pt-3.5">{children}</div>
}

function Slider({
  id,
  label,
  help,
  value,
  shown,
  limits: [min, max, step],
  onChange,
}: {
  id: string
  label: string
  help: string
  value: number
  shown: string
  limits: readonly [number, number, number]
  onChange: (n: number) => void
}) {
  return (
    <div className="mb-5">
      <label htmlFor={id} className="flex justify-between gap-3 font-semibold">
        {label}
        <output htmlFor={id} className="whitespace-nowrap tabular-nums text-primary">
          {shown}
        </output>
      </label>
      <input
        id={id}
        type="range"
        className="h-9 w-full accent-primary"
        min={Math.min(min, value)}
        max={Math.max(max, value)}
        step={step}
        value={value}
        aria-valuetext={shown}
        onChange={(e) => onChange(Number(e.target.value))}
      />
      <p className="text-sm text-muted-foreground">{help}</p>
    </div>
  )
}

const OVER: Record<NonNullable<Verdict['over']>, MessageKey> = {
  gpu: 'mgr.fitsNot.gpu',
  memory: 'mgr.fitsNot.memory',
  cpu: 'mgr.fitsNot.cpu',
}

function SettingsStep({
  title,
  instance,
  view,
  base,
  model,
  room,
  onApply,
}: {
  title: string
  instance: InferenceInstanceCR
  view: InferenceServiceView
  base: Record<string, string>
  model: CatalogModel | undefined
  room: Room
  onApply: (params: Record<string, string>) => void
}) {
  const { t, tm, locale } = useI18n()
  const [from] = useState(() => tuningOf(base, model))
  const [tuning, setTuning] = useState<Tuning>(from)
  const set = (part: Partial<Tuning>) => setTuning((cur) => ({ ...cur, ...part }))
  const params = tunedParameters(base, from, tuning)
  const patch = parameterPatch(instance.spec.parameters ?? {}, params)
  const asked = JSON.stringify(patch)

  const [answer, setAnswer] = useState<{ asked: string; verdict: Verdict }>()
  useEffect(() => {
    let live = true
    const timer = setTimeout(() => {
      void frame.inference.tryParameters(instance, JSON.parse(asked)).then((a) => {
        if (live) setAnswer({ asked, verdict: verdictOf(a, room) })
      })
    }, 300)
    return () => {
      live = false
      clearTimeout(timer)
    }
    // The room moves with every reading; the question does not.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [asked, instance.metadata.namespace, instance.metadata.name])
  // A verdict is of the settings it was asked for: never of those on screen now.
  const verdict = answer?.asked === asked ? answer.verdict : undefined

  const ro = instance.status?.rollout
  // Anything else the operator would change with it: the user sees it before applying.
  const others = ro?.pending && !ro.failed ? (ro.pending.changes ?? []) : []
  const nothing = !ro?.pending && Object.keys(patch).length === 0
  const outage = formatDuration(view.state?.lastLoadSeconds ?? view.def.typicalLoadSeconds)

  return (
    <>
      <Top title={title} />
      <Middle>
        <Slider
          id="mgr-context"
          label={t('mgr.context')}
          help={t('mgr.context.help')}
          value={tuning.contextK}
          shown={t('mgr.unit.k', { n: formatAmount(tuning.contextK, locale) })}
          limits={LIMITS.contextK}
          onChange={(contextK) => set({ contextK })}
        />
        <Slider
          id="mgr-parallel"
          label={t('mgr.parallel')}
          help={t('mgr.parallel.help')}
          value={tuning.parallel}
          shown={String(tuning.parallel)}
          limits={LIMITS.parallel}
          onChange={(parallel) => set({ parallel })}
        />
        <Slider
          id="mgr-cpu"
          label={t('mgr.cpu')}
          help={t('mgr.cpu.help')}
          value={tuning.threads}
          shown={t('mgr.threads', { n: tuning.threads })}
          limits={LIMITS.threads}
          onChange={(threads) => set({ threads })}
        />
        <Slider
          id="mgr-reasoning"
          label={t('mgr.reasoning')}
          help={t('mgr.reasoning.help')}
          value={Math.max(0, tuning.reasoning ?? 0)}
          shown={
            tuning.reasoning === undefined
              ? t('mgr.reasoning.default')
              : tuning.reasoning < 0
                ? t('mgr.reasoning.unlimited')
                : tuning.reasoning === 0
                  ? t('mgr.reasoning.none')
                  : String(tuning.reasoning)
          }
          limits={LIMITS.reasoning}
          onChange={(reasoning) => set({ reasoning })}
        />
        {(model?.mmproj || model?.hfRepo) && (
          <label className="mb-5 flex min-h-11 items-center justify-between gap-3 font-semibold">
            {t('mgr.images')}
            <input
              type="checkbox"
              className="size-6 accent-primary"
              checked={tuning.images}
              onChange={(e) => set({ images: e.target.checked })}
            />
          </label>
        )}
        <details className="border-t pt-2">
          <summary className="flex min-h-11 cursor-pointer items-center font-semibold">{t('mgr.more')}</summary>
          <pre className="whitespace-pre-wrap rounded-md bg-card p-3 font-mono text-sm [overflow-wrap:anywhere]">
            {Object.entries(params)
              .map(([k, v]) => `${k}: ${v}`)
              .join('\n')}
          </pre>
        </details>
      </Middle>
      <Foot>
        <p
          role="status"
          className={`mb-2 font-bold ${!verdict ? 'text-muted-foreground' : verdict.fits ? 'text-accent' : 'text-destructive'}`}
        >
          {!verdict
            ? t('mgr.checking')
            : verdict.fits
              ? `✓ ${t('mgr.fits')}`
              : `✕ ${t(verdict.over ? OVER[verdict.over] : 'mgr.refused')}`}
        </p>
        {verdict?.refusal && (
          <p className="mb-2 max-h-24 overflow-y-auto text-sm text-muted-foreground [overflow-wrap:anywhere]">{verdict.refusal}</p>
        )}
        {verdict?.gpuMiB !== undefined && verdict.gpuLimitMiB !== undefined && (
          <div className="mb-3">
            <div className="flex justify-between text-sm">
              <span>{t('mgr.gpu')}</span>
              <span className={`tabular-nums ${verdict.gpuMiB > verdict.gpuLimitMiB ? 'text-destructive' : 'text-muted-foreground'}`}>
                {formatAmount(verdict.gpuMiB / 1024, locale)} / {formatAmount(verdict.gpuLimitMiB / 1024, locale)} {t('mgr.unit.gib')}
              </span>
            </div>
            <div className="mt-1.5 h-3 overflow-hidden rounded bg-background" aria-hidden="true">
              <i
                className="block h-full bg-primary transition-[width] motion-reduce:transition-none"
                style={{ width: `${Math.min(100, (verdict.gpuMiB / verdict.gpuLimitMiB) * 100)}%` }}
              />
            </div>
          </div>
        )}
        <div className="mb-3 space-y-1 text-sm text-muted-foreground">
          {verdict && !verdict.fits && verdict.over && <p>{t(verdict.over === 'cpu' ? 'mgr.reduceCpu' : 'mgr.reduce')}</p>}
          {verdict?.fits && (
            <>
              <p>{nothing ? t('mgr.unchanged') : t(`mgr.outage.${view.def.role}` as MessageKey, { dur: tm(outage) })}</p>
              {!nothing && <p>{t('mgr.margin')}</p>}
              {!nothing && !ro?.lastGood && <p className="text-warning">{t('mgr.noBack')}</p>}
              {others.length > 0 && (
                <div className="max-h-28 overflow-y-auto text-warning [overflow-wrap:anywhere]">
                  {t('mgr.also')}
                  <ul className="list-disc pl-5">
                    {others.map((c) => (
                      <li key={c}>{c}</li>
                    ))}
                  </ul>
                </div>
              )}
            </>
          )}
        </div>
        <Button className="min-h-11 w-full" disabled={!verdict?.fits || nothing} onClick={() => onApply(params)}>
          {t('mgr.apply')}
        </Button>
      </Foot>
    </>
  )
}

/** Writes the settings, then follows the operator: it finishes, or undoes it, on its own. */
function ApplyStep({
  instance: i,
  params,
  name,
  onClose,
}: {
  instance: InferenceInstanceCR
  params: Record<string, string>
  name: string
  onClose: () => void
}) {
  const { t } = useI18n()
  const started = useRef(false)
  const [generation, setGeneration] = useState<number>()
  const [now, setNow] = useState(i)
  const [error, setError] = useState<{ key?: ChangeError['key']; text?: string }>()

  useEffect(() => {
    // Once, whatever React mounts twice: it is a write.
    if (started.current) return
    started.current = true
    void (async () => {
      try {
        // The latest, so that the write is refused only if someone is faster than this.
        const fresh = await frame.inference.get(i.metadata.namespace, i.metadata.name)
        const patch = parameterPatch(fresh.spec.parameters ?? {}, params)
        setGeneration(await submitChange(frame.inference, fresh, patch, sleep))
      } catch (e) {
        setError(e instanceof ChangeError ? { key: e.key } : { text: e instanceof Error ? e.message : String(e) })
      }
    })()
  }, [i, params])

  const progress = generation === undefined ? undefined : progressOf(now, generation)
  const phase = error ? 'refused' : (progress?.phase ?? 'running')
  const step = progress?.step ?? 0
  const over = phase !== 'running' && phase !== 'rollingBack'
  useEffect(() => {
    if (generation === undefined || over) return
    const timer = setInterval(() => {
      // A read that fails is tried again: the operator does not wait for this window.
      frame.inference.get(i.metadata.namespace, i.metadata.name).then(setNow, () => {})
    }, 3000)
    return () => clearInterval(timer)
  }, [generation, over, i.metadata.namespace, i.metadata.name])

  const undone = phase === 'rollingBack' || phase === 'rolledBack'
  const details = error?.text ?? progress?.message
  const mark = (n: number): [string, string] => {
    if (undone && n === 2) return ['✕', 'text-destructive']
    if (undone && n === 3) return ['○', 'text-muted-foreground']
    if (phase === 'done' || n < step) return ['✓', '']
    if (n === step && phase === 'running') return ['●', 'font-semibold']
    return ['○', 'text-muted-foreground']
  }

  return (
    <>
      <Top title={name} />
      <Middle>
        <DialogDescription className="sr-only">{t('mgr.prog.wait')}</DialogDescription>
        <div aria-live="polite">
          {phase !== 'refused' && (
            <ol className="mb-5">
              {([0, 1, 2, 3] as const).map((n) => {
                const [icon, tone] = mark(n)
                return (
                  <li key={n} className={`flex gap-3 py-2 ${tone}`}>
                    <span
                      aria-hidden="true"
                      className={`w-5 text-center ${icon === '✓' ? 'text-accent' : icon === '●' ? 'animate-pulse text-primary motion-reduce:animate-none' : ''}`}
                    >
                      {icon}
                    </span>
                    {t(`mgr.prog.${n}`, { name })}
                  </li>
                )
              })}
              {undone && (
                <li className="flex gap-3 py-2">
                  <span aria-hidden="true" className={`w-5 text-center ${phase === 'rolledBack' ? 'text-accent' : 'text-primary'}`}>
                    {phase === 'rolledBack' ? '✓' : '●'}
                  </span>
                  {t('mgr.prog.back')}
                </li>
              )}
            </ol>
          )}
          {phase === 'running' && (
            <p className="text-sm text-muted-foreground">{t(now.status?.rollout?.lastGood ? 'mgr.prog.wait' : 'mgr.noBack')}</p>
          )}
          {phase === 'done' && <p className="font-bold text-accent">{t('mgr.prog.done', { name })}</p>}
          {undone && (
            <>
              <p className="mb-2 font-bold text-warning">{t('mgr.prog.failed')}</p>
              <p>{t(phase === 'rolledBack' ? 'mgr.prog.restored' : 'mgr.prog.restoring')}</p>
            </>
          )}
          {phase === 'refused' && <p className="font-bold text-warning">{t(error?.key ?? 'mgr.prog.refused')}</p>}
        </div>
        {details && (
          <details className="mt-4 border-t pt-2">
            <summary className="flex min-h-11 cursor-pointer items-center font-semibold">{t('mgr.details')}</summary>
            <pre className="whitespace-pre-wrap rounded-md bg-card p-3 font-mono text-xs [overflow-wrap:anywhere]">{details}</pre>
          </details>
        )}
      </Middle>
      <Foot>
        <Button className="min-h-11 w-full" variant={over ? 'default' : 'outline'} onClick={onClose}>
          {t(over ? 'mgr.prog.close' : 'common.close')}
        </Button>
      </Foot>
    </>
  )
}
