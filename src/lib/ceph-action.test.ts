import { describe, expect, it } from 'vitest'
import { translate, type Message } from '@/i18n'
import { shownPhase, activeFlags, crToCephAction, isOverdue, describeAction, newActionBody, newActionError, type HearthCephActionCR } from './ceph-action'

const en = (m: Message | string) => (typeof m === 'string' ? m : translate('en', m.key, m.params))

function cr(spec: HearthCephActionCR['spec'], status?: HearthCephActionCR['status']): HearthCephActionCR {
  return { metadata: { name: 'x', namespace: 'hearthrack-system' }, spec, status }
}

describe('ceph actions', () => {
  it('maps the CR, with no status as Pending', () => {
    const a = crToCephAction(cr({ action: 'OSDOut', osdID: 8 }))
    expect(a.phase).toBe('Pending')
    expect(a.osdID).toBe(8)
    expect(a.flag).toBe('')
  })

  it('lists the flags held now, soonest end first', () => {
    const items = [
      crToCephAction(cr({ action: 'SetFlag', flag: 'noout' }, { phase: 'Active', expiresAt: '2026-11-13T20:00:00Z' })),
      crToCephAction(cr({ action: 'SetFlag', flag: 'noscrub' }, { phase: 'Done' })),
      crToCephAction(cr({ action: 'SetFlag', flag: 'nobackfill' }, { phase: 'Active', expiresAt: '2026-11-13T19:00:00Z' })),
      crToCephAction(cr({ action: 'OSDOut', osdID: 8 }, { phase: 'Done' })),
    ]
    expect(activeFlags(items).map((a) => a.flag)).toEqual(['nobackfill', 'noout'])
  })

  it('validates the form', () => {
    expect(newActionError('OSDOut', '8', '')).toBeNull()
    expect(newActionError('OSDOut', 'osd.8', '')).not.toBeNull()
    expect(newActionError('SetFlag', '', '120')).toBeNull()
    expect(newActionError('SetFlag', '', '2')).not.toBeNull()
    expect(newActionError('SetFlag', '', '2000')).not.toBeNull()
  })

  it('builds an object the CRD accepts: osdID or flag, never both', () => {
    const now = new Date('2026-11-13T18:04:05.123Z')
    const out = newActionBody('hearthrack-system', 'OSDOut', 8, '', 0, now)
    expect(out.spec).toEqual({ action: 'OSDOut', osdID: 8 })
    expect(out.metadata.name).toMatch(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/)
    const flag = newActionBody('hearthrack-system', 'SetFlag', null, 'nodeep-scrub', 30, now)
    expect(flag.spec).toEqual({ action: 'SetFlag', flag: 'nodeep-scrub', durationMinutes: 30 })
    expect(flag.metadata.name).toBe('setflag-nodeep-scrub-20261113-180405')
  })

  it('says what out and restart cost', () => {
    expect(en(describeAction('OSDOut', 8, '', 0))).toContain('active+clean')
    expect(en(describeAction('SetFlag', null, 'noout', 120))).toContain('120 minutes')
  })

  it('tells a sent gesture from one not sent yet', () => {
    expect(shownPhase(crToCephAction(cr({ action: 'OSDRestart', osdID: 8 }, { phase: 'Pending' })))).toBe('Pending')
    expect(
      shownPhase(crToCephAction(cr({ action: 'OSDRestart', osdID: 8 }, { phase: 'Pending', sentAt: '2026-11-13T18:00:00Z' }))),
    ).toBe('InProgress')
  })

  it('calls a flag overdue once its end has passed with a grace, unless it was set by hand', () => {
    const now = new Date('2026-11-13T20:05:00Z')
    const held = (status: HearthCephActionCR['status']) => crToCephAction(cr({ action: 'SetFlag', flag: 'noout' }, status))
    expect(isOverdue(held({ phase: 'Active', expiresAt: '2026-11-13T20:00:00Z' }), now)).toBe(true)
    expect(isOverdue(held({ phase: 'Active', expiresAt: '2026-11-13T20:04:00Z' }), now)).toBe(false)
    expect(isOverdue(held({ phase: 'Active', expiresAt: '2026-11-13T20:00:00Z', flagWasSet: true }), now)).toBe(false)
    expect(isOverdue(held({ phase: 'Done', expiresAt: '2026-11-13T20:00:00Z' }), now)).toBe(false)
  })
})
