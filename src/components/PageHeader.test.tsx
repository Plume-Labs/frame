import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { PageHeader } from '@/components/Primitives'
import { TuningDashboard } from '@/components/TuningDashboard'
import { stateAfterSuccess } from '@/hooks/useLiveResource'
import { translate, translatePlural } from '@/i18n'
import { I18nContext } from '@/i18n/context'

const inFrench = (node: React.ReactNode) =>
  renderToStaticMarkup(
    <I18nContext.Provider
      value={{
        locale: 'fr',
        setLocale: () => {},
        t: (k, p) => translate('fr', k, p),
        tm: (m) => translate('fr', m.key, m.params),
        tn: (b, c, p) => translatePlural('fr', b, c, p),
      }}
    >
      {node}
    </I18nContext.Provider>,
  )

const button = (html: string) => html.match(/<button[^>]*>/)![0]

describe('PageHeader', () => {
  it('keeps the refresh button disabled during a manual reload', () => {
    const state = { phase: 'ready' as const, data: null, refreshing: true }
    expect(inFrench(<PageHeader state={state} onReload={() => {}} />)).toContain('disabled=""')
  })

  it('disables the refresh button while loading, and only then', () => {
    const loading = inFrench(<PageHeader state={{ phase: 'loading' }} onReload={() => {}} />)
    const ready = inFrench(<PageHeader state={{ phase: 'ready', data: null }} onReload={() => {}} />)
    expect(button(loading)).toContain('disabled=""')
    expect(button(ready)).not.toContain('disabled=""')
  })

  it('says everything of its own in the current language', () => {
    const html = inFrench(<PageHeader state={{ phase: 'ready', data: null, lastRead: Date.now() }} onReload={() => {}} />)
    const text = html.replace(/<[^>]*>/g, ' ')
    expect(text).toContain(translate('fr', 'common.refresh'))
    expect(text).toContain('lu il y a')
    expect(text).not.toMatch(/Refresh|\bread\b|\bago\b/)
  })

  it('gives no age to a reading kept current by a watch', () => {
    const state = stateAfterSuccess(null, Date.now(), true)
    expect(inFrench(<PageHeader state={state} onReload={() => {}} />)).not.toContain('lu il y a')
  })

  it('draws no card body for a dashboard with nothing to put in it', () => {
    const html = inFrench(
      <TuningDashboard stats={[]} onReload={() => {}} entitiesTitle="" entities={[]} entityKey={() => ''} renderEntity={() => null} />,
    )
    expect(html).not.toContain('data-slot="card-content"')
  })

  it('dates nothing it has not read', () => {
    expect(inFrench(<PageHeader state={{ phase: 'loading' }} onReload={() => {}} />)).not.toContain('lu il y a')
  })
})
