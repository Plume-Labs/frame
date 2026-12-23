// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it } from 'vitest'
import { useListWindow } from '@/components/ListWindow'
import { FILTER_FROM, PAGE } from '@/lib/list-window'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

type Node = { name: string; down: boolean }
const nodes = (n: number, down: (i: number) => boolean = () => false): Node[] =>
  Array.from({ length: n }, (_, i) => ({ name: `n${String(i).padStart(3, '0')}`, down: down(i) }))

function List({ items }: { items: Node[] }) {
  const list = useListWindow(items, { label: 'list.filterNode', text: (n) => [n.name], rank: (n) => (n.down ? 1 : 0) })
  return (
    <div>
      {list.filter}
      <ul>{list.rows.map((n) => <li key={n.name} data-down={n.down}>{n.name}</li>)}</ul>
      {list.more}
    </div>
  )
}

function mount(items: Node[]) {
  const container = document.createElement('div')
  act(() => createRoot(container).render(<List items={items} />))
  return container
}
const names = (c: HTMLElement) => [...c.querySelectorAll('li')].map((li) => li.textContent)

describe('useListWindow', () => {
  it('adds nothing to a small cluster', () => {
    const small = nodes(FILTER_FROM - 1, (i) => i === 4)
    const c = mount(small)
    expect(c.querySelector('input')).toBeNull()
    expect(c.querySelector('button')).toBeNull()
    expect(names(c)).toEqual(small.map((n) => n.name))
  })

  it('on a large cluster, labels the filter, says how many are shown and puts problems first', () => {
    const big = nodes(PAGE * 3, (i) => i % 40 === 39)
    const c = mount(big)
    const input = c.querySelector('input')!
    expect(input.getAttribute('aria-label')).toBeTruthy()
    const rows = [...c.querySelectorAll('li')]
    expect(rows.length).toBe(PAGE)
    const problems = big.filter((n) => n.down).length
    expect(rows.slice(0, problems).every((li) => li.dataset.down === 'true')).toBe(true)
    const status = c.querySelector('[role="status"]')!.textContent!
    expect(status).toContain(String(PAGE))
    expect(status).toContain(String(big.length))

    act(() => c.querySelector('button')!.click())
    expect(c.querySelectorAll('li').length).toBe(Math.min(big.length, PAGE * 2))
  })

  it('says when the filter leaves problems out', () => {
    const big = nodes(20, (i) => i === 3)
    const c = mount(big)
    const input = c.querySelector('input')!
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'n01')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(names(c).every((n) => n!.includes('n01'))).toBe(true)
    expect(c.querySelector('[role="status"] .text-warning')).not.toBeNull()
  })
})
