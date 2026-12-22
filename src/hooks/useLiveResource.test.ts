// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import type { LiveState } from './useLiveResource'
import { isBusy, isStaleRead, useLiveResource } from './useLiveResource'

// React's act() only does its extra flushing/checks when it knows it is
// running in a test environment.
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// useLiveResource drives watchPaths/pollInterval itself; mocked here so a
// test can fire a "watch changed" or "poll ticked" event on demand instead of
// running a real fetch stream or waiting out a real interval.
const watchCallbacks: Array<() => void> = []
const pollCallbacks: Array<() => void> = []

vi.mock('@/lib/k8s-watch', () => ({
  watchPaths: vi.fn((_paths: string[], onChange: () => void) => {
    watchCallbacks.push(onChange)
    return () => {}
  }),
  pollInterval: vi.fn((_ms: number, onChange: () => void) => {
    pollCallbacks.push(onChange)
    return () => {}
  }),
}))

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  watchCallbacks.length = 0
  pollCallbacks.length = 0
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  vi.restoreAllMocks()
})

function last<T>(arr: T[]): T {
  return arr[arr.length - 1]
}

/**
 * Run `fn`, then give pending promises a real tick to resolve before letting
 * `act` flush whatever state update results. `useLiveResource`'s fetch chain
 * resolves via microtasks with nothing else to await on, so a bare `act(fn)`
 * would return before the resulting `setState` ever ran.
 */
async function step(fn: () => void) {
  await act(async () => {
    fn()
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

function Harness({
  onState,
  fetcher,
  watch,
  pollMs,
  deps,
  onReload,
}: {
  onState: (s: LiveState<number>) => void
  fetcher: () => Promise<number>
  watch?: string[]
  pollMs?: number
  deps?: unknown[]
  onReload?: (reload: () => void) => void
}) {
  const { state, reload } = useLiveResource<number>(fetcher, deps ?? [], watch ?? [], pollMs)
  onState(state)
  useEffect(() => {
    onReload?.(reload)
  }, [onReload, reload])
  return null
}

describe('useLiveResource', () => {
  it('a watch event and a poll tick both refresh without ever flashing loading again', async () => {
    let n = 0
    const fetcher = vi.fn(async () => n++)
    const history: LiveState<number>[] = []

    await step(() => {
      root.render(
        createElement(Harness, {
          onState: (s) => history.push(s),
          fetcher,
          watch: ['/api/v1/nodes'],
          pollMs: 30_000,
        }),
      )
    })

    expect(last(history)).toMatchObject({ phase: 'ready', data: 0 })
    expect(watchCallbacks).toHaveLength(1)
    expect(pollCallbacks).toHaveLength(1)

    await step(() => watchCallbacks[0]())
    await step(() => pollCallbacks[0]())

    expect(fetcher).toHaveBeenCalledTimes(3)
    expect(last(history)).toMatchObject({ phase: 'ready', data: 2 })

    // The property this hook exists to guarantee: once the first load has
    // landed, neither refresh path may show 'loading' again — the view keeps
    // rendering what it has instead of flashing its skeleton. A future
    // refactor that swapped either path's `load` for `reload` would
    // fail this silently without a test pinning it down.
    const firstReady = history.findIndex((s) => s.phase === 'ready')
    expect(history.slice(firstReady + 1).some((s) => s.phase === 'loading')).toBe(false)
  })

  it('a manual reload keeps the data, unfit for writes until the read answers', async () => {
    let failure: unknown
    const fetcher = vi.fn(async () => {
      if (failure) throw failure
      return 7
    })
    const history: LiveState<number>[] = []
    const reloads: Array<() => void> = []
    await step(() =>
      root.render(createElement(Harness, { onState: (s) => history.push(s), fetcher, onReload: (r) => reloads.push(r) })),
    )

    act(() => last(reloads)())
    expect(last(history)).toMatchObject({ phase: 'ready', data: 7, refreshing: true })
    expect(isStaleRead(last(history))).toBe(true)
    await step(() => {})
    expect(isBusy(last(history))).toBe(false)
    expect(isStaleRead(last(history))).toBe(false)

    failure = new Error('503')
    await step(() => last(reloads)())
    expect(last(history)).toMatchObject({ phase: 'ready', data: 7, staleError: '503' })
    expect(isBusy(last(history))).toBe(false)

    failure = Object.assign(new Error('forbidden'), { statusCode: 403 })
    await step(() => last(reloads)())
    expect(last(history)).toEqual({ phase: 'error', message: 'forbidden', status: 403 })

    // Nothing to keep: retrying from an error shows loading.
    act(() => last(reloads)())
    expect(last(history)).toEqual({ phase: 'loading' })
  })

  it('shows loading in the render that changes deps, then reads again', async () => {
    let n = 0
    const fetcher = vi.fn(async () => n++)
    const history: LiveState<number>[] = []
    const render = (deps: unknown[]) =>
      root.render(createElement(Harness, { onState: (s) => history.push(s), fetcher, deps }))

    await step(() => render(['a']))
    expect(last(history)).toMatchObject({ phase: 'ready', data: 0 })

    // Same deps, new array: nothing to re-read.
    await step(() => render(['a']))
    expect(fetcher).toHaveBeenCalledTimes(1)

    history.length = 0
    await step(() => render(['b']))
    // The render that sees the new deps is re-run with loading before the new
    // read lands, so the new deps are never committed over the old deps' data.
    const loadingAt = history.findIndex((s) => s.phase === 'loading')
    const newDataAt = history.findIndex((s) => s.phase === 'ready' && s.data === 1)
    expect(loadingAt).toBeGreaterThanOrEqual(0)
    expect(newDataAt).toBeGreaterThan(loadingAt)
    expect(last(history)).toMatchObject({ phase: 'ready', data: 1 })
    expect(fetcher).toHaveBeenCalledTimes(2)
  })

  it('keeps the last good data and marks it stale when a refresh fails', async () => {
    let fail = false
    const fetcher = vi.fn(async () => {
      if (fail) throw new Error('503')
      return 7
    })
    const history: LiveState<number>[] = []
    await step(() =>
      root.render(
        createElement(Harness, { onState: (s) => history.push(s), fetcher, pollMs: 30_000 }),
      ),
    )
    expect(last(history)).toMatchObject({ phase: 'ready', data: 7 })

    fail = true
    await step(() => pollCallbacks[0]())
    expect(last(history)).toMatchObject({ phase: 'ready', data: 7, staleError: '503' })

    fail = false
    await step(() => pollCallbacks[0]())
    const recovered = last(history)
    expect(recovered).toMatchObject({ phase: 'ready', data: 7 })
    expect((recovered as { staleError?: string }).staleError).toBeUndefined()
  })

  it('is an error when the first read fails, with nothing to keep', async () => {
    const history: LiveState<number>[] = []
    await step(() =>
      root.render(
        createElement(Harness, {
          onState: (s) => history.push(s),
          fetcher: async (): Promise<number> => {
            throw new Error('503')
          },
        }),
      ),
    )
    expect(last(history)).toEqual({ phase: 'error', message: '503' })
  })

  it('ignores a slow failure that arrives after a newer success', async () => {
    const pending: Array<{ resolve: (n: number) => void; reject: (e: Error) => void }> = []
    const fetcher = vi.fn(
      () =>
        new Promise<number>((resolve, reject) => {
          pending.push({ resolve, reject })
        }),
    )
    const history: LiveState<number>[] = []
    await step(() =>
      root.render(
        createElement(Harness, { onState: (s) => history.push(s), fetcher, pollMs: 30_000 }),
      ),
    )
    await step(() => pending[0].resolve(1)) // initial read
    await step(() => pollCallbacks[0]()) // request A (will be slow)
    await step(() => pollCallbacks[0]()) // request B (newer)
    await step(() => pending[2].resolve(2)) // B succeeds first
    await step(() => pending[1].reject(new Error('late'))) // A fails afterwards
    const final = last(history)
    expect(final).toMatchObject({ phase: 'ready', data: 2 })
    expect((final as { staleError?: string }).staleError).toBeUndefined()
  })

  it('marks a watched read live, and a polled one not', async () => {
    const history: LiveState<number>[] = []
    const fetcher = async () => 1
    await step(() =>
      root.render(createElement(Harness, { onState: (s) => history.push(s), fetcher, watch: ['/api/v1/nodes'] })),
    )
    expect(last(history)).toMatchObject({ phase: 'ready', live: true })

    act(() => root.unmount())
    root = createRoot(container)
    await step(() =>
      root.render(createElement(Harness, { onState: (s) => history.push(s), fetcher, pollMs: 30_000 })),
    )
    expect(last(history)).not.toHaveProperty('live')
  })

  it('a read started before a manual reload cannot end the reload with older data', async () => {
    const pending: Array<(n: number) => void> = []
    const fetcher = vi.fn(() => new Promise<number>((resolve) => { pending.push(resolve) }))
    const history: LiveState<number>[] = []
    const reloads: Array<() => void> = []
    await step(() => root.render(createElement(Harness, { onState: (s) => history.push(s), fetcher, pollMs: 30_000, onReload: (r) => reloads.push(r) })))
    await step(() => pending[0](1))
    await step(() => pollCallbacks[0]())
    await step(() => last(reloads)())
    await step(() => pending[1](1))
    expect(isStaleRead(last(history))).toBe(true)
    await step(() => pending[2](2))
    expect(last(history)).toMatchObject({ phase: 'ready', data: 2 })
    expect(isStaleRead(last(history))).toBe(false)
  })
})
