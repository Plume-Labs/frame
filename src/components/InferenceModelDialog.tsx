import { useEffect, useRef, useState, type ReactNode } from 'react'
import { ArrowLeft } from '@phosphor-icons/react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { createFrameClient, type InferenceServiceView } from '@/lib/frame-sdk'
import { ModelFileError, readModel, searchModels, type FoundModel, type ModelKind } from '@/lib/huggingface'
import {
  ChangeError,
  contextsToTry,
  enginesFor,
  formatAmount,
  LIMITS,
  newModel,
  parameterPatch,
  parametersFor,
  progressOf,
  runningParameters,
  submitChange,
  tunedParameters,
  tuningOf,
  unchangedSince,
  UnexpectedError,
  verdictOf,
  type CatalogModel,
  type InferenceInstanceCR,
  type NewModel,
  type Room,
  type Tuning,
  type Verdict,
} from '@/lib/inference-manager'
import { formatDuration } from '@/lib/inference-services'

const frame = createFrameClient()
const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))

/** What the dialog opens on: the model that runs, the search, or one of the catalog. */
export type DialogStart = { kind: 'tune' } | { kind: 'search' } | { kind: 'model'; name: string }

/** A model on its way: one of the catalog, or one found. */
type Pick = { name: string; kind: ModelKind; hf?: string }

/** Tunes the model an instance runs, or changes it: the whole screen on a phone. */
export function InferenceModelDialog({
  start,
  instance,
  view,
  catalog,
  have,
  room,
  onClose,
}: {
  start: DialogStart
  instance: InferenceInstanceCR
  view: InferenceServiceView
  catalog: CatalogModel[]
  /** Models already downloaded. */
  have: string[]
  room: Room
  onClose: () => void
}) {
  const [running] = useState(() => runningParameters(instance))
  const [pick, setPick] = useState<Pick | undefined>(start.kind === 'model' ? { name: start.name, kind: 'chat' } : undefined)
  const [search, setSearch] = useState<SearchState>({ query: '', kind: '' })
  const [step, setStep] = useState(start.kind === 'tune' ? 3 : pick ? 2 : 1)
  const [found, setFound] = useState<NewModel>()
  const [applying, setApplying] = useState<{ params: Record<string, string>; shown: string[] }>()
  // What the user set out from: the instance itself follows the server.
  const [opened] = useState(() => instance.spec.parameters ?? {})

  const runningModel = catalog.find((m) => m.name === running.model)
  const runningName = view.model ?? running.model ?? ''
  const name = pick ? pick.name : runningName
  const base = !pick ? running : parametersFor(running, found?.name ?? pick.name)

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent
        aria-describedby={undefined}
        className="flex h-dvh max-h-dvh max-w-none flex-col gap-0 rounded-none border-0 p-0 sm:h-auto sm:max-h-[92dvh] sm:max-w-[600px] sm:rounded-xl sm:border"
      >
        {applying ? (
          <ApplyStep instance={instance} opened={opened} {...applying} newModel={pick && found} name={name} onClose={onClose} />
        ) : step === 1 ? (
          <SearchStep
            instance={instance}
            running={running}
            catalog={catalog}
            have={have}
            room={room}
            state={search}
            onState={setSearch}
            onPick={(p) => {
              setPick(p)
              setFound(undefined)
              setStep(2)
            }}
          />
        ) : step === 2 && pick ? (
          <EngineStep
            pick={pick}
            running={runningModel}
            catalog={catalog}
            onBack={() => setStep(1)}
            onNext={(m, known) => {
              if (known) setPick({ name: known, kind: 'chat' })
              setFound(m)
              setStep(3)
            }}
          />
        ) : (
          <SettingsStep
            title={name}
            instance={instance}
            view={view}
            opened={opened}
            base={base}
            model={pick ? (found ? { name: found.name, ...asStrings(found.spec) } : catalog.find((m) => m.name === pick.name)) : runningModel}
            found={pick && found}
            replaces={pick && runningName}
            room={room}
            onBack={pick && (() => setStep(2))}
            onApply={(params, shown) => setApplying({ params, shown })}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

function asStrings(spec: Record<string, unknown>): Record<string, string> {
  return Object.fromEntries(Object.entries(spec).map(([k, v]) => [k, String(v)]))
}

function Steps({ n }: { n: number }) {
  const { t } = useI18n()
  return (
    <div className="flex gap-1.5 px-4 pt-3" role="img" aria-label={t('mgr.step', { n })}>
      {[1, 2, 3].map((i) => (
        <i key={i} className={`h-1 flex-1 rounded-sm ${i <= n ? 'bg-primary' : 'bg-secondary'}`} />
      ))}
    </div>
  )
}

interface SearchState {
  query: string
  kind: ModelKind | ''
}

const KINDS: [ModelKind | '', MessageKey][] = [
  ['', 'mgr.kind.all'],
  ['chat', 'mgr.kind.chat'],
  ['search', 'mgr.kind.search'],
  ['voice', 'mgr.kind.voice'],
]

function SearchStep({
  instance,
  running,
  catalog,
  have,
  room,
  state: { query, kind },
  onState,
  onPick,
}: {
  instance: InferenceInstanceCR
  running: Record<string, string>
  catalog: CatalogModel[]
  have: string[]
  room: Room
  state: SearchState
  onState: (s: SearchState) => void
  onPick: (p: Pick) => void
}) {
  const { t } = useI18n()
  const words = query.trim().toLowerCase()
  const local = kind === '' || kind === 'chat' ? catalog.filter((m) => m.name !== running.model && m.name.includes(words)) : []

  // The operator's own verdict on each, at the shortest conversation offered.
  const [verdicts, setVerdicts] = useState<Record<string, Verdict>>({})
  const names = catalog.map((m) => m.name).join(' ')
  useEffect(() => {
    let live = true
    for (const name of names.split(' ').filter((n) => n && n !== running.model).slice(0, 20)) {
      const params = { ...parametersFor(running, name), contextLength: String(LIMITS.contextK[0] * 1024) }
      void frame.inference.tryParameters(instance, parameterPatch(instance.spec.parameters ?? {}, params)).then((a) => {
        if (live) setVerdicts((cur) => ({ ...cur, [name]: verdictOf(a, room) }))
      })
    }
    return () => {
      live = false
    }
    // Once per catalog: the readings that move under it do not change the answer.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [names])

  // Only an adopted server downloads by itself.
  const online = running.adopt === 'true'
  const asked = `${kind} ${words}`
  const [found, setFound] = useState<{ asked: string; models: FoundModel[] | null }>()
  useEffect(() => {
    if (!online || words.length < 2) return
    let live = true
    const timer = setTimeout(() => {
      searchModels(words, kind).then(
        (models) => live && setFound({ asked, models }),
        () => live && setFound({ asked, models: null }),
      )
    }, 400)
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [online, asked, words, kind])
  const searching = online && words.length >= 2
  const answer = searching && found?.asked === asked ? found.models : undefined

  return (
    <>
      <Top title={t('mgr.pick')} />
      <Steps n={1} />
      <Middle>
        <label htmlFor="mgr-q" className="text-sm">{t(online ? 'mgr.hf.search' : 'mgr.hf.catalogOnly')}</label>
        <Input
          id="mgr-q"
          type="search"
          className="mt-1 h-[46px] text-base"
          placeholder={t('mgr.hf.placeholder')}
          maxLength={100}
          value={query}
          onChange={(e) => onState({ query: e.target.value, kind })}
        />
        <div className="my-3 flex gap-1.5 overflow-x-auto p-1">
          {KINDS.map(([k, label]) => (
            <Button key={k} variant={kind === k ? 'default' : 'outline'} className="min-h-11" aria-pressed={kind === k} onClick={() => onState({ query, kind: k })}>
              {t(label)}
            </Button>
          ))}
        </div>
        {local.map((m) => {
          const v = verdicts[m.name]
          return (
            <PickButton key={m.name} title={m.name} onClick={() => onPick({ name: m.name, kind: 'chat' })}>
              <span className={!v ? 'text-muted-foreground' : v.fits ? 'text-accent' : 'text-destructive'}>
                {!v ? t('mgr.checking') : v.fits ? `✓ ${t('mgr.fitsHere')}` : v.over ? `✕ ${t('mgr.fitsNot')}` : `✕ ${v.refusal || t('mgr.refused')}`}
                {have.includes(m.name) && t('mgr.have')}
              </span>
            </PickButton>
          )
        })}
        {answer?.map((m) => (
          <PickButton key={m.id} title={m.id} onClick={() => onPick({ name: m.id.split('/')[1], kind: m.kind, hf: m.id })}>
            <span className="text-muted-foreground">{t('mgr.hf.later')}</span>
          </PickButton>
        ))}
        <div role="status" className="text-sm text-muted-foreground">
          {searching && answer === undefined && t('mgr.hf.searching')}
          {answer === null && t('mgr.hf.offline')}
          {local.length === 0 && (!searching || answer?.length === 0) && t('mgr.hf.none')}
        </div>
      </Middle>
    </>
  )
}

function PickButton({ title, children, pressed, disabled, onClick }: {
  title: string
  children: ReactNode
  pressed?: boolean
  disabled?: boolean
  onClick?: () => void
}) {
  return (
    <button
      type="button"
      aria-pressed={pressed}
      disabled={disabled}
      onClick={onClick}
      className={`mb-2 block min-h-11 w-full rounded-[7px] border bg-card px-[15px] py-[13px] text-left outline-none hover:border-muted-foreground focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 ${pressed ? 'border-primary ring-1 ring-primary' : ''}`}
    >
      <b className="block [overflow-wrap:anywhere]">{title}</b>
      <span className="text-sm [overflow-wrap:anywhere]">{children}</span>
    </button>
  )
}

function EngineStep({ pick, running, catalog, onBack, onNext }: {
  pick: Pick
  running: CatalogModel | undefined
  catalog: CatalogModel[]
  onBack: () => void
  /** The model found, or the catalog's name for it when it is there already. */
  onNext: (m: NewModel | undefined, known?: string) => void
}) {
  const { t } = useI18n()
  const engines = enginesFor(pick.kind)
  const engine = engines.find((e) => e.available)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()

  const next = async () => {
    if (!pick.hf) return onNext(undefined)
    setBusy(true)
    setError(undefined)
    try {
      const m = newModel(await readModel(pick.hf), running)
      if (catalog.some((c) => c.name === m.name)) return onNext(undefined, m.name)
      // Start where it fits, as the operator sees it; at the shortest, its own verdict says why not.
      for (const k of contextsToTry(m.maxContextK)) {
        m.spec.contextLength = k * 1024
        if (verdictOf(await frame.inferenceModels.tryModel(m.name, m.spec)).fits) break
      }
      onNext(m)
    } catch (e) {
      setError(e instanceof ModelFileError ? t(e.key) : t('mgr.hf.offline'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <Top title={t('mgr.engine')} onBack={onBack} />
      <Steps n={2} />
      <Middle>
        <p className="mb-3.5 text-muted-foreground [overflow-wrap:anywhere]">{t('mgr.engine.help', { name: pick.name })}</p>
        {engines.map((e) => (
          <PickButton key={e.name} title={e.name} pressed={e === engine} disabled={!e.available}>
            <span className="text-muted-foreground">{t(e.why)}</span>
          </PickButton>
        ))}
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
      </Middle>
      <Foot>
        <Button className="min-h-11 w-full" disabled={!engine || busy} onClick={() => void next()}>
          {t(busy ? 'mgr.hf.reading' : 'mgr.next')}
        </Button>
      </Foot>
    </>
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
  opened,
  base,
  model,
  found,
  replaces,
  room,
  onBack,
  onApply,
}: {
  title: string
  instance: InferenceInstanceCR
  view: InferenceServiceView
  opened: Record<string, string>
  base: Record<string, string>
  model: CatalogModel | undefined
  /** Not in the catalog yet. */
  found?: NewModel
  /** The model this one takes the place of. */
  replaces?: string
  room: Room
  onBack?: () => void
  onApply: (params: Record<string, string>, shown: string[]) => void
}) {
  const { t, tm, locale } = useI18n()
  const [from] = useState(() => tuningOf(base, model))
  const [tuning, setTuning] = useState<Tuning>(from)
  const set = (part: Partial<Tuning>) => setTuning((cur) => ({ ...cur, ...part }))
  const params = tunedParameters(base, from, tuning)
  const patch = parameterPatch(opened, params)
  const asked = JSON.stringify(patch)
  // The server has no opinion on what it already runs.
  const same = !found && asked === '{}'

  const [answer, setAnswer] = useState<{ asked: string; verdict: Verdict }>()
  useEffect(() => {
    if (same) return
    let live = true
    const timer = setTimeout(() => {
      const ask = found
        ? frame.inferenceModels.tryModel(found.name, { ...found.spec, contextLength: Math.round(tuning.contextK * 1024), threads: tuning.threads })
        : frame.inference.tryParameters(instance, JSON.parse(asked))
      void ask.then((a) => {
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
  const verdict: Verdict | undefined = same ? { fits: true } : answer?.asked === asked ? answer.verdict : undefined

  const ro = instance.status?.rollout
  // Anything else the operator would change with it: the user sees it before applying.
  const others = ro?.pending && !ro.failed ? (ro.pending.changes ?? []) : []
  const nothing = !ro?.pending && Object.keys(patch).length === 0
  const outage = formatDuration(view.state?.lastLoadSeconds ?? view.def.typicalLoadSeconds)

  return (
    <>
      <Top title={replaces ? t('mgr.settings') : title} onBack={onBack} />
      {replaces && <Steps n={3} />}
      <Middle>
        {replaces && <p className="mb-3.5 font-semibold [overflow-wrap:anywhere]">{title}</p>}
        <Slider
          id="mgr-context"
          label={t('mgr.context')}
          help={t('mgr.context.help')}
          value={tuning.contextK}
          shown={t('mgr.unit.k', { n: formatAmount(tuning.contextK, locale) })}
          limits={found ? [LIMITS.contextK[0], found.maxContextK, LIMITS.contextK[2]] : LIMITS.contextK}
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
        {(found ? found.vision : model?.mmproj || model?.hfRepo) && (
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
            : same
              ? ''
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
              <p>
                {replaces && `${t('mgr.replaces', { name: replaces })} `}
                {nothing ? t('mgr.unchanged') : t(`mgr.outage.${view.def.role}` as MessageKey, { dur: tm(outage) })}
                {found && ` ${t('mgr.download')}`}
              </p>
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
        <Button className="min-h-11 w-full" disabled={!verdict?.fits || nothing} onClick={() => onApply(params, others)}>
          {t(replaces ? 'mgr.launch' : 'mgr.apply')}
        </Button>
      </Foot>
    </>
  )
}

/** Writes the settings, then follows the operator: it finishes, or undoes it, on its own. */
function ApplyStep({
  instance: i,
  opened,
  params,
  shown,
  newModel: found,
  name,
  onClose,
}: {
  instance: InferenceInstanceCR
  opened: Record<string, string>
  params: Record<string, string>
  /** The changes the user was told of, beside their own. */
  shown: string[]
  newModel?: NewModel
  name: string
  onClose: () => void
}) {
  const { t } = useI18n()
  const started = useRef(false)
  const [generation, setGeneration] = useState<number>()
  const [now, setNow] = useState(i)
  const [error, setError] = useState<{ key?: ChangeError['key']; text?: string }>()

  const [more, setMore] = useState<string[]>()
  const go = async (from: Record<string, string>, told: string[]) => {
    try {
      if (found) await frame.inferenceModels.add(found.name, found.spec)
      const fresh = await frame.inference.get(i.metadata.namespace, i.metadata.name)
      if (!unchangedSince(from, fresh.spec.parameters ?? {})) throw new ChangeError('mgr.err.moved')
      setGeneration(await submitChange(frame.inference, fresh, parameterPatch(opened, params), told, sleep))
    } catch (e) {
      if (e instanceof UnexpectedError) return setMore(e.changes)
      setError(e instanceof ChangeError ? { key: e.key } : { text: e instanceof Error ? e.message : String(e) })
    }
  }
  useEffect(() => {
    // Once, whatever React mounts twice: it is a write.
    if (started.current) return
    started.current = true
    void go(opened, shown)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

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

  if (more) {
    return (
      <>
        <Top title={name} />
        <Middle>
          <DialogDescription className="mb-2 font-bold text-warning">{t('mgr.more.changes')}</DialogDescription>
          <ul className="list-disc pl-5 text-sm [overflow-wrap:anywhere]">
            {more.map((c) => (
              <li key={c}>{c}</li>
            ))}
          </ul>
        </Middle>
        <Foot>
          <Button
            className="mb-2 min-h-11 w-full"
            onClick={() => {
              setMore(undefined)
              // The settings are stored by now: those are what must not have moved.
              void go(params, [...shown, ...more])
            }}
          >
            {t('mgr.apply')}
          </Button>
          <Button className="min-h-11 w-full" variant="outline" onClick={onClose}>
            {t('common.cancel')}
          </Button>
        </Foot>
      </>
    )
  }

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
