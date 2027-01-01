import { describe, it, expect, vi, afterEach } from 'vitest'
import { config, DEFAULT_CONFIG, loadConfig, isGitopsUrl, isPrepareCommands, PREPARE_COMMANDS_MAX, DEFAULT_DETECTION_SOURCE, DEFAULT_EXPECTED, detectionSource, expectedActivity, securityConfigError, sanitizeExpected, sanitizeUpdateApps, UPDATE_APPS_MAX } from './hearthrack-config'

/**
 * `authHeaders()` in hearthrack-config.ts reads a bare `window`, which does not
 * exist under vitest's `environment: 'node'` — referencing it throws a
 * ReferenceError before any assertion runs. Same stub every other suite that
 * reaches the SDK uses.
 */
function stubBrowser() {
  vi.stubGlobal('window', {})
}

function stubConfigMap(data: Record<string, string> | undefined) {
  stubBrowser()
  vi.stubGlobal(
    'fetch',
    vi.fn(
      async () =>
        new Response(JSON.stringify({ data }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        }),
    ),
  )
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('taskNamespace', () => {
  // The whole point of the field. hearthrack-uiproxy's TASK_NAMESPACE defaults to
  // hearthrack-system (cmd/uiproxy/main.go) and the shipped Deployment sets it to
  // hearthrack-system, so a console that has never been configured must look there
  // — not at `default`, which is where hearthrackNamespace points and where no
  // HearthTask has ever been written.
  it('defaults to hearthrack-system, where the recorder writes', () => {
    expect(DEFAULT_CONFIG.taskNamespace).toBe('hearthrack-system')
  })

  it('takes the stored value when the ConfigMap sets one', async () => {
    stubConfigMap({ 'config.json': JSON.stringify({ taskNamespace: 'hearthrack-audit' }) })
    await loadConfig()
    expect(config().taskNamespace).toBe('hearthrack-audit')
  })

  // A ConfigMap written before this field existed has no `taskNamespace` key.
  // `merge` must fall through to the default rather than let `undefined` reach
  // the path builder, which would produce
  // `/apis/.../namespaces/undefined/hearthtasks` — a 404 on every load.
  it('keeps the default when the stored config predates the field', async () => {
    stubConfigMap({ 'config.json': JSON.stringify({ hearthrackNamespace: 'hearthrack-system' }) })
    await loadConfig()
    expect(config().taskNamespace).toBe('hearthrack-system')
  })
})

describe('network.devices', () => {
  it('reads the list the console once shipped as its default as "every device", and keeps any other', async () => {
    for (const [stored, want] of [
      [['eth0', 'flannel.1', 'cni0'], []],
      [['eth0', 'flannel.1'], ['eth0', 'flannel.1']],
      [['cni0', 'flannel.1', 'eth0'], ['cni0', 'flannel.1', 'eth0']],
      [['eth0', 'flannel.1', 'cni0', 'wg0'], ['eth0', 'flannel.1', 'cni0', 'wg0']],
    ] as const) {
      stubConfigMap({ 'config.json': JSON.stringify({ network: { devices: stored } }) })
      await loadConfig()
      expect(config().network.devices).toEqual(want)
    }
  })
})

describe('storage.osdStableAfterMinutes', () => {
  it('prend une valeur positive du ConfigMap, et le défaut sinon', async () => {
    for (const [stored, want] of [
      [{ osdStableAfterMinutes: 15 }, 15],
      [{ osdStableAfterMinutes: 0 }, 60],
      [{ osdStableAfterMinutes: -5 }, 60],
      [{ osdStableAfterMinutes: 'soon' }, 60],
      [undefined, 60],
    ] as const) {
      stubConfigMap({ 'config.json': JSON.stringify({ storage: stored }) })
      await loadConfig()
      expect(config().storage.osdStableAfterMinutes).toBe(want)
    }
  })
})

describe('integrations.sandboxPods', () => {
  it('ships a selector that names no particular application', () => {
    expect(DEFAULT_CONFIG.integrations.sandboxPods.selector).toBe('app=sandbox')
  })

  // Only `sandboxPods` is read: a stored key the defaults do not define (such
  // as the 1.0 name of this integration) is ignored, never migrated, and
  // never surfaces in the merged config.
  it('ignores an integration key the defaults do not define', async () => {
    stubConfigMap({
      'config.json': JSON.stringify({ integrations: { legacySandbox: { namespace: '', selector: 'app=old' } } }),
    })
    await loadConfig()
    expect(config().integrations.sandboxPods.selector).toBe('app=sandbox')
    expect(Object.keys(config().integrations)).not.toContain('legacySandbox')
  })

  it('reads the selector stored under sandboxPods', async () => {
    stubConfigMap({
      'config.json': JSON.stringify({ integrations: { sandboxPods: { namespace: '', selector: 'app=new' } } }),
    })
    await loadConfig()
    expect(config().integrations.sandboxPods.selector).toBe('app=new')
  })
})

describe('workloads.extraOperableNamespaces', () => {
  it('is empty by default', () => {
    expect(DEFAULT_CONFIG.workloads.extraOperableNamespaces).toEqual([])
  })

  it('keeps namespace names and drops anything that is not one', async () => {
    stubConfigMap({
      'config.json': JSON.stringify({ workloads: { extraOperableNamespaces: ['team-a', 'Bad_Name', 42, 'team-b'] } }),
    })
    await loadConfig()
    expect(config().workloads.extraOperableNamespaces).toEqual(['team-a', 'team-b'])
  })

  it('keeps the default when the stored config predates the field', async () => {
    stubConfigMap({ 'config.json': JSON.stringify({ hearthrackNamespace: 'hearthrack-system' }) })
    await loadConfig()
    expect(config().workloads.extraOperableNamespaces).toEqual([])
  })
})

describe('updates', () => {
  it('is empty by default, which hides the prepare card', () => {
    expect(DEFAULT_CONFIG.updates).toEqual({ gitopsUrl: '', prepareCommands: '', apps: [] })
  })

  it('keeps an https link and the command text', async () => {
    stubConfigMap({
      'config.json': JSON.stringify({ updates: { gitopsUrl: 'https://example.test/gitops', prepareCommands: 'echo {sha}' } }),
    })
    await loadConfig()
    expect(config().updates).toEqual({ gitopsUrl: 'https://example.test/gitops', prepareCommands: 'echo {sha}', apps: [] })
  })

  it('drops a link that is not https', async () => {
    stubConfigMap({ 'config.json': JSON.stringify({ updates: { gitopsUrl: 'javascript:alert(1)' } }) })
    await loadConfig()
    expect(config().updates.gitopsUrl).toBe('')
  })
})

describe('updates, stricter', () => {
  it('refuses a link carrying credentials and a blank command text', async () => {
    stubConfigMap({
      'config.json': JSON.stringify({ updates: { gitopsUrl: 'https://user:token@example.test/x', prepareCommands: '   ' } }),
    })
    await loadConfig()
    expect(config().updates).toEqual({ gitopsUrl: '', prepareCommands: '', apps: [] })
  })
})

describe('updates validators shared with the Settings form', () => {
  it('accepts exactly what the loader keeps', () => {
    expect(isGitopsUrl('https://example.test/x')).toBe(true)
    expect(isGitopsUrl('http://example.test/x')).toBe(false)
    expect(isGitopsUrl('https://user:token@example.test/x')).toBe(false)
    expect(isPrepareCommands('echo {sha}')).toBe(true)
    expect(isPrepareCommands('   ')).toBe(false)
    expect(isPrepareCommands('x'.repeat(PREPARE_COMMANDS_MAX + 1))).toBe(false)
  })
})

describe('sanitizeUpdateApps', () => {
  const ok = { name: 'Fusora', namespace: 'app', prepareCommands: 'echo {sha}', gitopsUrl: 'https://example.test/g' }
  it('keeps a well-formed app', () => {
    expect(sanitizeUpdateApps([ok])).toEqual([ok])
  })
  it('drops hearthrack-system, bad namespaces, blank steps and duplicates, and a bad link without the app', () => {
    const out = sanitizeUpdateApps([
      { ...ok, namespace: 'hearthrack-system' },
      { ...ok, namespace: '../x' },
      { ...ok, prepareCommands: ' ' },
      ok,
      { ...ok, name: 'Twin' },
      { ...ok, namespace: 'other', gitopsUrl: 'http://insecure' },
    ])
    expect(out.map((a) => a.namespace)).toEqual(['app', 'other'])
    expect(out[1].gitopsUrl).toBe('')
  })
  it('is bounded and tolerates junk', () => {
    expect(sanitizeUpdateApps('x')).toEqual([])
    const many = Array.from({ length: UPDATE_APPS_MAX + 5 }, (_, i) => ({ ...ok, namespace: `app-${i}` }))
    expect(sanitizeUpdateApps(many)).toHaveLength(UPDATE_APPS_MAX)
  })
})

describe('expected activity', () => {
  const entry = { rules: ['R'], namespaces: ['ci'], users: [], reason: 'why' }

  it('ships entries its own loader keeps', () => {
    expect(sanitizeExpected(DEFAULT_EXPECTED)).toEqual(DEFAULT_EXPECTED)
  })

  it('takes the stored list, an empty one included, and the default when there is none', async () => {
    for (const [stored, want] of [
      [JSON.stringify([entry]), [entry]],
      ['[]', []],
      ['', DEFAULT_EXPECTED],
    ] as const) {
      stubConfigMap({ 'expected.json': stored })
      await loadConfig()
      expect(expectedActivity()).toEqual(want)
      expect(securityConfigError()).toBeUndefined()
    }
  })

  it('ignores a list written in the ConfigMap operators can edit', async () => {
    stubBrowser()
    vi.stubGlobal('fetch', vi.fn(async (url: string) =>
      url.endsWith('/cluster-control-config')
        ? new Response(JSON.stringify({ data: { 'config.json': JSON.stringify({ security: { expected: [entry] } }), 'expected.json': JSON.stringify([entry]) } }))
        : new Response('{}', { status: 404 })))
    await loadConfig()
    expect(expectedActivity()).toEqual(DEFAULT_EXPECTED)
    expect(securityConfigError()).toBeUndefined()
  })

  it('falls back to the shipped list and says why when the stored one is unreadable', async () => {
    stubConfigMap({ 'expected.json': '{}' })
    await loadConfig()
    expect(expectedActivity()).toEqual(DEFAULT_EXPECTED)
    expect(securityConfigError()).toBeTruthy()
  })

  it('drops an entry that is unbounded, unexplained, or holds one bad value', () => {
    for (const bad of [
      { namespaces: ['*'] },
      { namespaces: [] },
      { namespaces: [], users: ['*'] },
      { namespaces: ['Bad_Name'], users: ['system:serviceaccount:ci:bot'] },
      { namespaces: 'ci', users: ['system:serviceaccount:ci:bot'] },
      { rules: [] },
      { rules: ['Read*'] },
      { reason: ' ' },
    ]) expect(sanitizeExpected([{ ...entry, ...bad }]), JSON.stringify(bad)).toEqual([])
  })

  it('trims what the form leaves around commas', () => {
    expect(sanitizeExpected([{ ...entry, namespaces: ['ci', ' bench-*', ''] }])[0].namespaces).toEqual(['ci', 'bench-*'])
  })
})

describe('detectionSource', () => {
  const moved = { namespace: 'security', selector: 'app=sidekick', port: 2802 }

  it('takes the stored address, and the default with a reason when it is unusable', async () => {
    stubConfigMap({ 'falcosidekick.json': JSON.stringify(moved) })
    await loadConfig()
    expect(detectionSource()).toEqual(moved)
    for (const bad of [{ selector: ' ' }, { namespace: '../x' }, { port: 0 }, { port: '2801' }]) {
      stubConfigMap({ 'falcosidekick.json': JSON.stringify({ ...moved, ...bad }) })
      await loadConfig()
      expect(detectionSource(), JSON.stringify(bad)).toEqual(DEFAULT_DETECTION_SOURCE)
      expect(securityConfigError()).toBeTruthy()
    }
  })
})
