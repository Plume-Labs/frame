import { describe, expect, it } from 'vitest'

import nginxConf from '../../deploy/docker/nginx.conf?raw'
import { HOST as HUGGING_FACE } from './huggingface'

// The console's Content-Security-Policy is set by the nginx that serves it, far from the
// code it constrains: these keep the two in step.
function csp(): Map<string, string[]> {
  const m = /add_header Content-Security-Policy "([^"]+)"/.exec(nginxConf)
  if (!m) throw new Error('no Content-Security-Policy in deploy/docker/nginx.conf')
  return new Map(m[1].split(';').map((d) => d.trim().split(/\s+/)).map(([name, ...src]) => [name, src]))
}

describe('console CSP (deploy/docker/nginx.conf)', () => {
  it('lets the browser reach the host the model search calls', () => {
    expect(csp().get('connect-src')).toContain(new URL(HUGGING_FACE).origin)
  })

  it('allows no inline or evaluated script', () => {
    const script = csp().get('script-src') ?? csp().get('default-src')
    expect(script).toBeDefined()
    expect(script).not.toContain("'unsafe-inline'")
    expect(script).not.toContain("'unsafe-eval'")
  })

  it('reaches locations that set headers of their own', () => {
    // Without merge, a location with any add_header drops the server's, CSP included.
    const declaresOwn = /location [^{]+\{[^}]*add_header/.test(nginxConf)
    if (declaresOwn) expect(nginxConf).toMatch(/^\s*add_header_inherit merge;/m)
  })
})
