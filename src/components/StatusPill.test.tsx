import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { StatusPill } from '@/components/StatusPill'
import { NavigationContext } from '@/hooks/useNavigation'
import { translate, translatePlural } from '@/i18n'
import { I18nContext } from '@/i18n/context'

describe('StatusPill', () => {
  it('describes an unknown status with its reasons, not in title alone', () => {
    const html = renderToStaticMarkup(
      <I18nContext.Provider
        value={{
          locale: 'en',
          setLocale: () => {},
          t: (k, p) => translate('en', k, p),
          tm: (m) => translate('en', m.key, m.params),
          tn: (b, c, p) => translatePlural('en', b, c, p),
        }}
      >
        <NavigationContext.Provider value={{ screen: 'overview', navigate: () => {} }}>
          <StatusPill />
        </NavigationContext.Provider>
      </I18nContext.Provider>,
    )
    const id = html.match(/aria-describedby="([^"]+)"/)![1]
    const described = html.split(`id="${id}"`)[1]
    expect(described).toContain(translate('en', 'ov.unread.loading', { list: '' }))
  })
})
