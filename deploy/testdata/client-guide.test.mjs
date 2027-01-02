// Run with node --test deploy/testdata/client-guide.test.mjs. No client or server needed.
import test from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync } from 'node:fs'

import { clientGuide } from '../../web/client-guide.js'
import { setLanguage } from '../../web/i18n.js'

const site = 'https://ssh.example.com:8444'
const retiredAccess = /巡检|get_host_info|\/api\/inspect|\bCLI\b|本地\s*MCP|\bstdio\b|aissh-local|AISSH_PROFILE|\.config\/aissh\/(codex|claude)\.json|\baissh["']?\s+mcp\b/

test('unsupported modes do not generate connection instructions', () => {
  assert.throws(() => clientGuide(site, 'unsupported'), RangeError)
  assert.throws(() => clientGuide(site, 'cli'), RangeError)
})

test('the default is remote Codex, with a public endpoint and no local installation', () => {
  const g = clientGuide(site + '/')
  assert.deepEqual(g, clientGuide(site, 'remote', 'codex'))
  assert.equal(g.endpoint, site + '/mcp')
  assert.equal(g.steps[0].command, `codex mcp add aissh-remote --bearer-token-env-var=AISSH_MCP_TOKEN --url '${site}/mcp'`)
  assert.doesNotMatch(JSON.stringify(g), /go install|\.local\/bin|aissh login/)
  assert.match(g.prompt, /list_hosts/)
  assert.equal(clientGuide('http://[::1]:8022').endpoint, 'http://[::1]:8022/mcp')
  assert.equal(clientGuide('http://127.0.0.1:8022').endpoint, 'http://127.0.0.1:8022/mcp')
  assert.equal(clientGuide('http://ssh.example.com').steps.some(s => s.command), false)
})

test('a manual connection needs only a compatible client and a dedicated Bearer field', () => {
  const g = clientGuide(site, 'remote', 'manual')
  assert.equal(g.endpoint, site + '/mcp')
  assert.equal(g.steps.some(step => step.command), false)
  assert.match(g.prompt, /Streamable HTTP.*Bearer/)
  assert.doesNotMatch(g.prompt, /AISSH_MCP_TOKEN|go install|mcp add/)
})

test('all guides expose separate copy actions and stop at missing authorization or confirmation', () => {
  for (const mode of ['remote', 'api']) {
    for (const tool of mode === 'remote' ? ['codex', 'claude', 'manual'] : ['codex', 'claude']) {
      const g = clientGuide(site + '/?ignored=private#tasks/1', mode, tool)
      assert.doesNotMatch(JSON.stringify(g), /private|#tasks\/1/)
      assert.match(g.prompt, /未授权/)
      assert.match(g.prompt, /确认目标 ID/)
      assert.match(g.prompt, /待审批.*不重复提交/)
      assert.doesNotMatch(g.prompt, /read -rs|aissh" login/)
      assert.doesNotMatch(g.prompt, retiredAccess)
      assert.doesNotMatch(JSON.stringify(g), /go install|\.local\/bin|releases\/latest/)
      const register = mode === 'remote' && tool !== 'manual' ? [g.steps[0].command] : []
      assert.deepEqual(g.steps.map(s => s.command).filter(cmd => cmd?.includes('mcp add')), register)
      assert.deepEqual(g.prompt.split('\n').filter(line => line.includes('mcp add')), register)
      for (const s of g.steps) {
        assert.ok(s.title && s.hint)
        assert.doesNotMatch([s.title, s.hint, s.command].join('\n'), retiredAccess)
        if (s.command) {
          assert.ok(s.label)
          assert.doesNotMatch(s.command, /[\r\n]/)
        }
      }
    }
  }
})

test('the API guide verifies the token before any task submission', () => {
  const { steps, prompt } = clientGuide(site, 'api')
  assert.match(steps[1].command, /curl -q -fsS -H @- .*\/api\/doctor/)
  assert.match(steps[2].hint, /manual.*逐条审批.*automatic.*自动执行/)
  assert.match(prompt, /GET .*\/api\/doctor.*GET \/api\/hosts.*POST \/api\/tasks/)
})

for (const sh of ['/bin/bash', '/bin/zsh']) {
  for (const locale of ['zh-CN', 'en']) {
    const name = sh + ' (' + locale + ') keeps references literal during registration and credentials out of argv'
    test(name, { skip: !existsSync(sh) }, (t) => {
      setLanguage(locale)
      t.after(() => setLanguage('zh-CN'))
      // Only shell builtins and stubs. Even an expanded environment reference
      // or empty input must never turn into an argument or a new connection.
      const run = (command, input = 'sample\n') => {
        const script = `
          codex() {
            if [[ $1 == mcp ]]; then printf '%s\\n' "$@"
            elif [[ $AISSH_MCP_TOKEN == sample ]]; then printf '%s\\n' "$@" connected
            fi
          }
          claude() { codex "$@"; }
          curl() {
            IFS= read -r header
            [[ $header == 'Authorization: Bearer sample' ]] && printf '%s\\n' "$@"
          }
          ${command}`
        const flags = sh.endsWith('zsh') ? ['-f'] : ['--noprofile', '--norc']
        const r = spawnSync(sh, [...flags, '-c', script], {
          input, encoding: 'utf8', env: { PATH: '', HOME: '/mock home', AISSH_MCP_TOKEN: 'ambient' },
        })
        assert.equal(r.stderr, '')
        assert.doesNotMatch(r.stdout, /sample|ambient/)
        return r.stdout.trim().split('\n')
      }
      for (const tool of ['codex', 'claude']) {
        const [add, launch] = clientGuide(site, 'remote', tool).steps
        assert.deepEqual(run(add.command), tool === 'claude'
          ? ['mcp', 'add', '--transport', 'http', 'aissh-remote', site + '/mcp', '--header', 'Authorization: Bearer ${AISSH_MCP_TOKEN}']
          : ['mcp', 'add', 'aissh-remote', '--bearer-token-env-var=AISSH_MCP_TOKEN', '--url', site + '/mcp'])
        const start = run(launch.command)
        assert.ok(start.at(-1).includes('connected'))
        if (tool === 'codex') assert.equal(start.at(-2), 'shell_environment_policy.filters.AISSH_MCP_TOKEN="exclude"')
        assert.doesNotMatch(run(launch.command, '\n').join(), /connected/)
      }
      const api = clientGuide(site, 'api')
      assert.deepEqual(run(api.steps[1].command).slice(-5), ['-q', '-fsS', '-H', '@-', site + '/api/doctor'])
    })
  }
}
