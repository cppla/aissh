// Run with node --test deploy/testdata/client-guide.test.mjs. No client or server needed.
import test from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync, readFileSync } from 'node:fs'

// The browser module lives in a package without a Node module type.
const file = new URL('../../web/client-guide.js', import.meta.url)
const { clientGuide } = await import('data:text/javascript;base64,' + readFileSync(file).toString('base64'))
const site = 'https://ssh.example.com:8444'

test('the default is remote Codex, with a public endpoint and no local installation', () => {
  const g = clientGuide(site + '/')
  assert.deepEqual(g, clientGuide(site, 'remote', 'codex'))
  assert.equal(g.endpoint, site + '/mcp')
  assert.match(g.steps[0].command, /codex mcp add aissh-remote --url .* --bearer-token-env-var AISSH_MCP_TOKEN$/)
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
  for (const mode of ['remote', 'local', 'cli', 'api']) {
    for (const tool of ['codex', 'claude']) {
      const g = clientGuide(site + '/?ignored=private#tasks/1', mode, tool)
      assert.doesNotMatch(JSON.stringify(g), /private|#tasks\/1/)
      assert.match(g.prompt, /未授权/)
      assert.match(g.prompt, /确认目标 ID/)
      assert.doesNotMatch(g.prompt, /read -rs|aissh" login/)
      for (const s of g.steps) {
        assert.ok(s.title && s.hint)
        if (s.command) {
          assert.ok(s.label)
          assert.doesNotMatch(s.command, /[\r\n]/)
        }
      }
    }
  }
})

test('local MCP forwards only its dedicated profile path, and CLI verifies with doctor', () => {
  for (const tool of ['codex', 'claude']) {
    const { steps: [install, login, add] } = clientGuide(site, 'local', tool)
    const profile = `AISSH_PROFILE="$HOME/.config/aissh/${tool}.json"`
    assert.ok(install.command.includes('install -m 755 ./aissh "$HOME/.local/bin/aissh"'))
    assert.ok(clientGuide(site, 'local', tool).prompt.includes('https://github.com/cppla/aissh/releases/latest'))
    assert.equal(login.command, `${profile} "$HOME/.local/bin/aissh" login '${site}'`)
    assert.ok(add.command.includes(' aissh-local '))
    assert.ok(add.command.endsWith(`--env ${profile} -- "$HOME/.local/bin/aissh" mcp`))
    assert.doesNotMatch(add.command, /TOKEN|Bearer/)
  }
  const { steps } = clientGuide(site, 'cli')
  assert.equal(steps[1].command, `"$HOME/.local/bin/aissh" login '${site}'`)
  assert.equal(steps[2].command, '"$HOME/.local/bin/aissh" doctor')
})

for (const sh of ['/bin/bash', '/bin/zsh']) {
  test(sh + ' keeps references literal during registration and credentials out of argv', { skip: !existsSync(sh) }, () => {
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
      const args = run(add.command)
      assert.ok(args.includes('aissh-remote'))
      const local = run(clientGuide(site, 'local', tool).steps[2].command)
      assert.deepEqual(local.slice(-5), ['--env', `AISSH_PROFILE=/mock home/.config/aissh/${tool}.json`, '--', '/mock home/.local/bin/aissh', 'mcp'])
      assert.ok(args.includes(site + '/mcp'))
      assert.equal(args.at(-1), tool === 'claude' ? 'Authorization: Bearer ${AISSH_MCP_TOKEN}' : 'AISSH_MCP_TOKEN')
      const start = run(launch.command)
      assert.ok(start.at(-1).includes('connected'))
      if (tool === 'codex') assert.equal(start.at(-2), 'shell_environment_policy.filters.AISSH_MCP_TOKEN="exclude"')
      assert.doesNotMatch(run(launch.command, '\n').join(), /connected/)
    }
    const api = clientGuide(site, 'api')
    assert.deepEqual(run(api.steps[1].command).slice(-5), ['-q', '-fsS', '-H', '@-', site + '/api/doctor'])
  })
}
