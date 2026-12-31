import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { StatusBadge, type StatusDomain } from './StatusBadge'
import cephAction from '../../api/hearthrack/v1beta1/hearthcephaction_types.go?raw'
import osdReplacement from '../../api/hearthrack/v1beta1/hearthosdreplacement_types.go?raw'
import install from '../../api/hearthrack/v1beta1/hearthinstall_types.go?raw'
import update from '../../api/hearthrack/v1beta1/hearthupdate_types.go?raw'
import task from '../../api/hearthrack/v1beta1/hearthtask_types.go?raw'

const badge = (domain: StatusDomain, phase: string) => renderToStaticMarkup(createElement(StatusBadge, { domain, phase }))

/** The enum the CRD puts on `status.phase`, so a phase added in Go cannot be left unlabelled here. */
function crdPhases(source: string): string[] {
  const found = source.match(/kubebuilder:validation:Enum=([\w;]+)\n(?:\s*\/\/.*\n)*\s*Phase +string/)
  if (!found) throw new Error('no phase enum in the types file')
  return found[1].split(';')
}

describe('StatusBadge', () => {
  it.each([
    ['cephAction', cephAction],
    ['osdReplacement', osdReplacement],
    ['install', install],
    ['update', update],
    ['task', task],
  ] as const)('knows every %s phase of the CRD', (domain, source) => {
    const unknown = badge(domain, 'NoSuchPhase')
    for (const phase of crdPhases(source)) {
      expect(badge(domain, phase), phase).not.toBe(unknown.replace('NoSuchPhase', phase))
    }
  })

  it('shows an unknown value as is, including an object key', () => {
    expect(badge('pod', 'toString')).toContain('toString')
  })
})
