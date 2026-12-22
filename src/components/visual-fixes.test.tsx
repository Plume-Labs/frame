import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it } from 'vitest'

import { OneClickUpdateCard } from '@/components/OneClickUpdateCard'
import { buttonVariants } from '@/components/ui/button-variants'
import { catalogues, fixed, setNumberLocale, translate } from '@/i18n'
import type { ReleaseView } from '@/lib/frame-sdk'
import { canOfferPowerOn, postStateLabel, powerStateLabel } from '@/lib/machines'

const release: ReleaseView = {
  name: 'v2', version: '2.0.0', channel: 'stable', notes: '', images: {}, rollbackSafeTo: '', verified: true, revoked: false,
} as ReleaseView

const card = (reasons: Parameters<typeof OneClickUpdateCard>[0]['reasons']) =>
  renderToStaticMarkup(
    createElement(OneClickUpdateCard, { releases: [release], requests: [], reasons, runningImages: [], error: '', onChanged: () => {} }),
  )

describe('one-click update button', () => {
  it('offers "anyway" only when forcing can lift the refusal', () => {
    expect(card([{ key: 'runningJobs', count: 1 }])).toContain(catalogues.en['updates.oneclick.buttonForce'])
    expect(card([{ key: 'osdReplacementsActive', count: 1 }])).not.toContain(catalogues.en['updates.oneclick.buttonForce'])
  })
})

describe('destructive colour', () => {
  it('takes its text colour from the theme, over the default button too', () => {
    const classes = buttonVariants({ variant: 'destructive' })
    expect(classes).toContain('text-destructive-foreground')
    expect(classes).not.toContain('text-white')
  })
})

describe('French', () => {
  afterEach(() => setNumberLocale('en'))

  it('writes decimals in the current language', () => {
    expect(fixed(1234.5, 1)).toBe('1234.5')
    setNumberLocale('fr')
    expect(fixed(1234.5, 1)).toBe('1234,5')
  })

  it('never leaves a breaking space before high punctuation', () => {
    for (const [key, value] of Object.entries(catalogues.fr)) expect(value, key).not.toMatch(/ [?!:;»]|« /)
  })

  it('agrees counted messages', () => {
    expect(translate('fr', 'updates.reason.runningJobs', { count: 1 })).toBe('1 tâche en cours')
    expect(translate('fr', 'updates.reason.runningJobs', { count: 2 })).toBe('2 tâches en cours')
  })

  it('translates known BMC states and passes unknown ones through', () => {
    for (const m of [powerStateLabel('On'), postStateLabel('InPost'), postStateLabel('FinishedPost')])
      expect(translate('fr', m.key)).toBe(catalogues.fr[m.key as keyof typeof catalogues.fr])
    expect(translate('fr', postStateLabel('SomethingNew').key)).toBe('SomethingNew')
  })
})

describe('canOfferPowerOn', () => {
  const now = new Date('2026-01-01T12:00:00Z')
  const on = { powerState: 'On', lastProbeAt: now.toISOString() }

  it('hides it only for a machine freshly known to be on', () => {
    expect(canOfferPowerOn(on, false, now)).toBe(false)
    expect(canOfferPowerOn(on, true, now)).toBe(true)
    expect(canOfferPowerOn({ ...on, lastProbeAt: '2025-01-01T00:00:00Z' }, false, now)).toBe(true)
    expect(canOfferPowerOn({ ...on, powerState: 'Off' }, false, now)).toBe(true)
  })
})
