import { describe, expect, it } from 'vitest'
import { FILTER_FROM, PAGE, windowList } from './list-window'

type Row = { name: string; bad?: boolean }
const fleet = (n: number, bad: (i: number) => boolean = () => false): Row[] =>
  Array.from({ length: n }, (_, i) => ({ name: `node-${String(i).padStart(3, '0')}`, bad: bad(i) }))
const opts = { query: '', limit: PAGE, text: (r: Row) => [r.name], rank: (r: Row) => (r.bad ? 1 : 0) }

describe('windowList', () => {
  it('leaves a small list exactly as it was, whatever the query', () => {
    const small = fleet(FILTER_FROM - 1, (i) => i === 5)
    const w = windowList(small, { ...opts, query: 'zzz' })
    expect(w.active).toBe(false)
    expect(w.rows).toEqual(small)
  })

  it('filters a small list that already had a filter, without reordering it', () => {
    const small = fleet(4, (i) => i === 3)
    const w = windowList(small, { ...opts, always: true })
    expect(w.active).toBe(true)
    expect(w.rows).toEqual(small)
    expect(windowList(small, { ...opts, always: true, query: 'node-001' }).rows.map((r) => r.name)).toEqual(['node-001'])
  })

  it('puts every problem first and never renders past the limit', () => {
    const big = fleet(200, (i) => i % 37 === 0)
    const w = windowList(big, opts)
    const problems = big.filter((r) => r.bad).length
    expect(w.rows.length).toBe(PAGE)
    expect(w.rows.slice(0, problems).every((r) => r.bad)).toBe(true)
    expect(w.rows.length + w.folded).toBe(w.matched)
  })

  it('counts the problems the query hides', () => {
    const big = fleet(30, (i) => i === 2 || i === 21)
    const w = windowList(big, { ...opts, query: 'node-02' })
    expect(w.rows.every((r) => r.name.includes('node-02'))).toBe(true)
    expect(w.hiddenProblems).toBe(big.filter((r) => r.bad && !r.name.includes('node-02')).length)
    expect(w.matched).toBeLessThan(w.total)
  })

  it('folds nothing when the limit covers the matches', () => {
    const w = windowList(fleet(30), { ...opts, limit: 1000 })
    expect(w.folded).toBe(0)
    expect(w.rows.length).toBe(w.total)
  })
})
