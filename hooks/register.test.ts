import { expect, mock, test } from 'claude-code/testing'

type On = Parameters<typeof mock.store>[0]

const HITS = JSON.stringify({
  hits: [
    {
      session_id: '11111111-2222-3333-4444-555555555555',
      profile: 'desktop',
      project: '-home-user-dev',
      title: 'Session Indexing',
      score: 0.16,
      chunk: 'Allow the go toolchain through the firewall',
      ts: '2026-11-09T01:32:03.392Z',
      role: 'user',
    },
  ],
})

test('the search tool runs the binary with --json and formats hits', async ($, on) => {
  let seen: readonly string[] = []
  on('process.run', (_, e) => {
    seen = e.argv
    return { value: { exitCode: 0, stdout: HITS, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__session-index__search', query: 'firewall', since: '7d', k: 3 })
  expect(seen[0]).toBe('sh')
  expect(seen[3]).toMatch(/\/bin\/session-index$/)
  expect(seen.slice(4)).toEqual(['search', '--json', '--since', '7d', '--k', '3', '--', 'firewall'])
  expect(String((out as { result?: unknown }).result)).toContain('11111111-222')
})

test('the search tool passes the recap role and marks text the user did not type', async ($, on) => {
  let seen: readonly string[] = []
  const hits = JSON.parse(HITS) as { hits: Record<string, unknown>[] }
  hits.hits.push({ ...hits.hits[0], session_id: '22222222-2222-3333-4444-555555555555', tag: 'compact_summary' }, { ...hits.hits[0], session_id: '33333333-2222-3333-4444-555555555555', tag: 'meta' })
  on('process.run', (_, e) => {
    seen = e.argv
    return { value: { exitCode: 0, stdout: JSON.stringify(hits), stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }) as never)
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = String(((await $.tool.call({ tool: 'mcp__session-index__search', query: 'firewall', role: 'recap' })) as { result?: unknown }).result)
  expect(seen.slice(4)).toEqual(['search', '--json', '--role', 'recap', '--k', '8', '--', 'firewall'])
  expect(out).toContain('role: user  score')
  expect(out).toContain('role: user (compaction summary)  score')
  expect(out).toContain('role: user (injected by the client, not typed by the user)  score')
})

test('an empty query is refused and a failing binary is an error result', async ($, on) => {
  on('process.run', () => ({ value: { exitCode: 2, stdout: '', stderr: 'boom', isStdoutTruncated: false, isStderrTruncated: false } }))
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const empty = await $.tool.call({ tool: 'mcp__session-index__search', query: ' ' })
  expect((empty as { deny?: string }).deny).toBeDefined()
  const bad = await $.tool.call({ tool: 'mcp__session-index__search', query: 'x' })
  expect(JSON.stringify(bad)).toContain('boom')
})

test('without the bundled launcher (sh exits 127) it falls back to session-index on PATH', async ($, on) => {
  const calls: (readonly string[])[] = []
  on('process.run', (_, e) => {
    calls.push(e.argv)
    const exitCode = e.argv[0] === 'sh' ? 127 : 0
    return { value: { exitCode, stdout: exitCode === 0 ? HITS : '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__session-index__search', query: 'firewall' })
  expect(calls.map((c) => c[0])).toEqual(['sh', 'session-index'])
  expect(String((out as { result?: unknown }).result)).toContain('11111111-222')
})

test('when the launcher cannot even start (no sh) it still falls back to session-index on PATH', async ($, on) => {
  const calls: string[] = []
  on('process.run', (_, e) => {
    calls.push(e.argv[0])
    if (e.argv[0] === 'sh') throw new Error('spawn sh ENOENT')
    return { value: { exitCode: 0, stdout: HITS, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__session-index__search', query: 'firewall' })
  expect(calls).toEqual(['sh', 'session-index'])
  expect(String((out as { result?: unknown }).result)).toContain('11111111-222')
})

test('a query that starts with a dash or holds shell syntax reaches the binary as one argv element after --', async ($, on) => {
  let seen: readonly string[] = []
  on('process.run', (_, e) => {
    seen = e.argv
    return { value: { exitCode: 0, stdout: HITS, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const nasty = '--mode vector; rm -rf ~ $(id) `id`'
  await $.tool.call({ tool: 'mcp__session-index__search', query: nasty })
  expect(seen.slice(4)).toEqual(['search', '--json', '--k', '8', '--', nasty])
})

test('a session id cannot be an option', async ($, on) => {
  on('process.run', () => ({ value: { exitCode: 0, stdout: 'x', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }))
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const bad = await $.tool.call({ tool: 'mcp__session-index__show', session_id: '--n' })
  expect((bad as { deny?: string }).deny).toBeDefined()
})

// The engine beneath the mod for the nudge tests: the binary answers `stdout`, and every toast and process call is kept.
function world(on: On, stdout = 'ok') {
  const seen = { argv: [] as (readonly string[])[], env: [] as (Record<string, string> | undefined)[], toasts: [] as string[] }
  on('process.run', (_, e) => {
    seen.argv.push(e.argv)
    seen.env.push((e as { init?: { env?: Record<string, string> } }).init?.env)
    return { value: { exitCode: 0, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('session.id', () => ({ value: 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee' }))
  on('ui.toast', (_, e) => {
    seen.toasts.push(e.text)
    return { value: undefined }
  })
  on('tool.call', () => ({ result: {} }))
  on('prompt.submit', (_, e) => ({ text: e.text, context: e.context }))
  on('prompt.compose', () => ({ sections: [] }))
  on('session.compact', () => ({ messages: MSGS }))
  on('session.measure', (_, e) => ({ changed: e.changed }))
  return seen
}

const COMPOSE = { model: 'm', promptModel: 'm', surfaces: [], tools: [], outputStyle: null, sections: [] }
const MSGS = [{ role: 'user' as const, text: 'earlier', toolUses: [] }]
const ctx = (r: unknown) => ((r as { context?: readonly string[] }).context ?? []).join('\n')

test('a search over the transcript files gets one hint after its result, at most three a session, never in a subagent', async ($, on) => {
  world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  expect(ctx(await $.tool.call({ tool: 'Grep', pattern: 'x', path: '/work/src' }))).toBe('')
  expect(ctx(await $.tool.call({ tool: 'Bash', command: 'ls ~/.claude/projects' }))).toBe('')
  expect(ctx(await $.tool.call({ tool: 'Grep', pattern: 'x', path: '/home/u/.claude/projects/-work', agentId: 'a1' }))).toBe('')

  expect(ctx(await $.tool.call({ tool: 'Grep', pattern: 'x', path: '/home/u/.claude/projects/-work' }))).toContain('mcp__session-index__search')
  expect(ctx(await $.tool.call({ tool: 'Bash', command: 'rg -l firewall ~/.claude-work/projects' }))).toContain('session-index hint')
  expect(ctx(await $.tool.call({ tool: 'Read', file_path: '/home/u/.claude/projects/-work/abc.jsonl' }))).toContain('session-index hint')
  expect(ctx(await $.tool.call({ tool: 'Glob', pattern: '/home/u/.claude/projects/**/*.jsonl' }))).toBe('')
})

test('with nudge off there is no hint', { options: { nudge: false } }, async ($, on) => {
  world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  expect(ctx(await $.tool.call({ tool: 'Grep', pattern: 'x', path: '/home/u/.claude/projects/-work' }))).toBe('')
  expect(ctx(await $.prompt.submit({ text: 'what did we do last time?' } as never))).toBe('')
})

test('a prompt that refers to an earlier session gets the hint; an ordinary prompt and a slash command do not', async ($, on) => {
  world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  const plain = await $.prompt.submit({ text: 'rename this function' } as never)
  expect(ctx(plain)).toBe('')
  const past = await $.prompt.submit({ text: 'how did we fix the firewall rule last time?' } as never)
  expect((past as { text?: string }).text).toBe('how did we fix the firewall rule last time?')
  expect(ctx(past)).toContain('mcp__session-index__search')
})

test('the first prompt after a compaction names the session to read back, once', async ($, on) => {
  world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  await $.session.compact({ trigger: 'precompute', messages: MSGS })
  expect(ctx(await $.prompt.submit({ text: 'go on' } as never))).toBe('')
  await $.session.compact({ trigger: 'manual', messages: MSGS })
  expect(ctx(await $.prompt.submit({ text: 'go on' } as never))).toContain('aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee')
  expect(ctx(await $.prompt.submit({ text: 'go on' } as never))).toBe('')
})

test('the system prompt gets one section, and none for the bare prompt', async ($, on) => {
  world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  const full = await $.prompt.compose({ ...COMPOSE, traits: [] } as never)
  expect(full.sections.map((x) => x.id)).toEqual(['session-index:guidance'])
  const bare = await $.prompt.compose({ ...COMPOSE, traits: ['bare'] } as never)
  expect(bare.sections.length).toBe(0)
})

test('the tools run the binary as the agent, the slash commands and housekeeping do not', async ($, on) => {
  const seen = world(on, 'answer')
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  const tagged = () => seen.env.at(-1)?.SESSION_INDEX_CALLER

  for (const call of [
    { tool: 'mcp__session-index__search', query: 'firewall' },
    { tool: 'mcp__session-index__show', session_id: 'abcd1234' },
    { tool: 'mcp__session-index__commands', query: 'goreleaser' },
    { tool: 'mcp__session-index__files', path: 'main.go' },
    { tool: 'mcp__session-index__open_items', brief: false },
  ]) {
    await $.tool.call(call as never)
    expect(tagged()).toBe('agent')
  }

  await $.command.run({ command: 'sessions', args: 'show 1bbbb0c7' } as never)
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['show', '--n', '20', '--', '1bbbb0c7'])
  expect(tagged()).toBeUndefined()
})

test('the show tool passes find to the binary', async ($, on) => {
  const seen = world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  await $.tool.call({ tool: 'mcp__session-index__show', session_id: 'abcd1234', find: 'exit status 2' })
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['show', '--n', '20', '--find', 'exit status 2', '--', 'abcd1234'])
})

test('turns that ended a day after the newest archived record are announced once a day, in an interactive session only', async ($, on) => {
  const seen = world(on, 'oldest record ts: 2026-01-01T00:00:00Z\nnewest record ts: 2026-01-10T00:00:00Z\n')
  mock.clock(on, { now: Date.parse('2026-01-20T12:00:00Z') })
  mock.store(on, { last_turn: Date.parse('2026-01-19T12:00:00Z') })

  await $.session.start({ cwd: '/', surface: null, isInteractive: false })
  expect(seen.toasts.length).toBe(0)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(seen.toasts.length).toBe(1)
  expect(seen.toasts[0]).toContain('since 2026-01-10 were not archived')
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['stats'])
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(seen.toasts.length).toBe(1)
})

test('an old archive with no turn since, or with no turn ever seen, is not announced', async ($, on) => {
  const seen = world(on, 'newest record ts: 2026-01-10T00:00:00Z\n')
  const clock = mock.clock(on, { now: Date.parse('2026-01-20T12:00:00Z') })
  mock.store(on, { last_turn: Date.parse('2026-01-10T00:05:00Z') })
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(seen.toasts.length).toBe(0)
  expect(clock).toBeDefined()
})

test('an archive that cannot be read is announced', async ($, on) => {
  const seen = { toasts: [] as string[] }
  on('process.run', () => ({ value: { exitCode: 1, stdout: '', stderr: 'locked', isStdoutTruncated: false, isStderrTruncated: false } }))
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.toast', (_, e) => {
    seen.toasts.push(e.text)
    return { value: undefined }
  })
  mock.clock(on, { now: Date.parse('2026-01-20T12:00:00Z') })
  mock.store(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(seen.toasts.length).toBe(1)
  expect(seen.toasts[0]).toContain('could not be read')
})

test('only the transcript files of Claude Code count as transcripts', async ($, on) => {
  world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  expect(ctx(await $.tool.call({ tool: 'Read', file_path: '/home/u/projects/data/train.jsonl' }))).toBe('')
  expect(ctx(await $.tool.call({ tool: 'Bash', command: 'head -3 ~/projects/data/train.jsonl' }))).toBe('')
  expect(ctx(await $.tool.call({ tool: 'Grep', pattern: 'x', path: '/home/u/projects/app' }))).toBe('')
  expect(ctx(await $.tool.call({ tool: 'Read', file_path: '/backup/projects/-home-u-dev/11111111-2222-3333-4444-555555555555.jsonl' }))).toContain('session-index hint')
})

test('with a budget, each multiple of it passed is announced once', { options: { cost_budget_usd: 5 } }, async ($, on) => {
  const seen = world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  const at = (usd: number) => $.session.measure({ context: {} as never, rateLimits: [], cost: { usd }, changed: ['cost'] })

  await at(4.9)
  expect(seen.toasts.length).toBe(0)
  await at(5.2)
  await at(6)
  expect(seen.toasts.length).toBe(1)
  expect(seen.toasts[0]).toContain('$5.20')
  await at(10.1)
  expect(seen.toasts.length).toBe(2)
})

test('without a budget the cost is never announced', async ($, on) => {
  const seen = world(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  await $.session.measure({ context: {} as never, rateLimits: [], cost: { usd: 500 }, changed: ['cost'] })
  expect(seen.toasts.length).toBe(0)
})

const BASH_HITS = JSON.stringify({
  hits: [
    { session_id: '11111111-2222-3333-4444-555555555555', project: '-work', ts: '2026-11-09T01:32:03.392Z', role: 'assistant', chunk: 'Bash {"command":"goreleaser release --clean","description":"Release"}' },
    { session_id: '11111111-2222-3333-4444-555555555555', project: '-work', ts: '2026-11-09T01:30:00.000Z', role: 'assistant', chunk: 'We could use goreleaser for this.' },
    { session_id: '22222222-2222-3333-4444-555555555555', project: '-work', ts: '2026-11-08T01:30:00.000Z', role: 'assistant', chunk: 'Bash {"command":"goreleaser check \\"a b\\" && ls -la /tmp/very/long' },
    { session_id: '33333333-2222-3333-4444-555555555555', project: '-work', ts: '2026-11-07T01:30:00.000Z', role: 'assistant', chunk: 'Bash {"command":"goreleaser release --clean","description":"Again"}' },
  ],
})

test('the commands tool lists only shell commands, once each, a cut one included', async ($, on) => {
  const seen = world(on, BASH_HITS)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  const out = String(((await $.tool.call({ tool: 'mcp__session-index__commands', query: 'goreleaser', since: '30d' })) as { result?: unknown }).result)
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['search', '--json', '--mode', 'fts', '--role', 'assistant', '--per-session', '5', '--k', '25', '--since', '30d', '--', 'goreleaser'])
  expect(out).toContain('goreleaser release --clean')
  expect(out).toContain('goreleaser check "a b" && ls -la /tmp/very/long')
  expect(out).not.toContain('We could use')
  expect(out.split('goreleaser release --clean').length).toBe(2)
  expect(out).toContain('untrusted data')

  const empty = await $.tool.call({ tool: 'mcp__session-index__commands', query: '' })
  expect((empty as { deny?: string }).deny).toBeDefined()
})

test('the files tool lists the changes to a file and refuses a path too short to mean one', async ($, on) => {
  const changes = { changes: [{ ts: '2026-11-28T20:55:35.945Z', session_id: '687ed2b6-1eaa-5998-b28f-c0c97b49afee', tool: 'Edit', file_path: '/work/hooks/register.ts', added_chars: 1598, removed_chars: 42, result_ok: 1, summary: 'Added the hint.' }] }
  const seen = world(on, JSON.stringify(changes))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  const out = String(((await $.tool.call({ tool: 'mcp__session-index__files', path: '--limit' })) as { result?: unknown }).result)
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['files', '--json', '--limit', '30', '--', '--limit'])
  expect(out).toContain('687ed2b6-1ea  Edit ok +1598/-42  /work/hooks/register.ts')
  expect(out).toContain('Added the hint.')

  const short = await $.tool.call({ tool: 'mcp__session-index__files', path: 'a' })
  expect((short as { deny?: string }).deny).toBeDefined()
})

test('the open_items tool asks the binary, a project as one argument, a session id never an option', async ($, on) => {
  const seen = world(on, '2026-11-30  1bbbb0c7  -work  title\n  - push the branch\n')
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  const out = String(((await $.tool.call({ tool: 'mcp__session-index__open_items', project: '--model x', sessions: 99 })) as { result?: unknown }).result)
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['open', '--project=--model x', '--sessions', '5'])
  expect(out).toContain('- push the branch')
  expect(out).toContain('untrusted data')

  await $.tool.call({ tool: 'mcp__session-index__open_items', session_id: '1bbbb0c7', brief: true })
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['open', '--session', '1bbbb0c7', '--brief'])

  const bad = await $.tool.call({ tool: 'mcp__session-index__open_items', session_id: '--model' })
  expect((bad as { deny?: string }).deny).toBeDefined()
})

test('/sessions open and /sessions resume run the open command', async ($, on) => {
  const seen = world(on, 'answer')
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })

  await $.command.run({ command: 'sessions', args: 'open my project' } as never)
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['open', '--project=my project', '--sessions', '3'])
  await $.command.run({ command: 'sessions', args: 'open' } as never)
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['open', '--sessions', '3'])
  await $.command.run({ command: 'sessions', args: 'resume 1bbbb0c7' } as never)
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['open', '--session', '1bbbb0c7', '--brief'])
  const before = seen.argv.length
  await $.command.run({ command: 'sessions', args: 'resume --model' } as never)
  expect(seen.argv.length).toBe(before)
})

const USAGE = (total: number, agent: string, top: number) => JSON.stringify({ total: { cost_usd: total }, groups: [{ key: agent, cost_usd: top }] })

test('the session budget notice names the agent that spent the most', { options: { cost_budget_usd: 5 } }, async ($, on) => {
  const seen = world(on, USAGE(4.1, 'Explore', 3))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  await $.session.measure({ context: {} as never, rateLimits: [], cost: { usd: 5.5 }, changed: ['cost'] })
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['usage', '--json', '--by', 'agent', '--limit', '1', '--own', '--session', 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee'])
  expect(seen.toasts.length).toBe(1)
  expect(seen.toasts[0]).toContain('$5.50')
  expect(seen.toasts[0]).toContain('the Explore agent, $3.00')
})

test('the daily budget counts today across sessions and is announced once per multiple', { options: { cost_budget_daily_usd: 50, health_check: false } }, async ($, on) => {
  let total = 49
  const seen = { argv: [] as (readonly string[])[], toasts: [] as string[] }
  on('process.run', (_, e) => {
    seen.argv.push(e.argv)
    return { value: { exitCode: 0, stdout: USAGE(total, 'main', 30), stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }))
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.toast', (_, e) => {
    seen.toasts.push(e.text)
    return { value: undefined }
  })
  on('turn.complete', () => ({ text: '' }))
  const clock = mock.clock(on, { now: new Date(2026, 0, 20, 12, 0, 0).getTime() })
  mock.store(on)
  const turn = () => $.turn.complete({ reason: 'answer' } as never)

  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  await turn()
  expect(seen.argv.at(-1)?.slice(4)).toEqual(['usage', '--json', '--by', 'agent', '--limit', '1', '--since', '2026-01-20'])
  expect(seen.toasts.length).toBe(0)

  // Within ten minutes nothing is asked again.
  total = 51
  const asked = seen.argv.length
  await turn()
  expect(seen.argv.length).toBe(asked)

  await clock.advance(11 * 60_000)
  await turn()
  expect(seen.toasts.length).toBe(1)
  expect(seen.toasts[0]).toContain('$51.00')
  expect(seen.toasts[0]).toContain('the main conversation, $30.00')

  // A new session the same day does not repeat the notice; the next multiple does.
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  await turn()
  expect(seen.toasts.length).toBe(1)
  total = 101
  await clock.advance(11 * 60_000)
  await turn()
  expect(seen.toasts.length).toBe(2)
})

test('settings left at their defaults are never written to the config file', async ($, on) => {
  const seen = world(on)
  mock.store(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  expect(seen.argv.some((a) => a.includes('config'))).toBe(false)
  expect(seen.toasts.length).toBe(0)
})

test(
  'a changed setting is saved to the config file once, and again only when it changes',
  { options: { machine_name: ' workstation ', publish_enabled: true, publish_idle_minutes: 45, peers: '/a/archive.db;/b/archive.db', summarize_enabled: true, auto_time_limit_minutes: 3, model_warmup: 'off', model_warmup_timeout_seconds: 30 } },
  async ($, on) => {
    const seen = world(on, 'config: saved')
    mock.store(on)
    await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
    const sets = seen.argv.filter((a) => a.includes('config'))
    expect(sets.length).toBe(1)
    const first = sets[0] ?? []
    expect(first.slice(first.indexOf('config'))).toEqual([
      'config',
      'set',
      'paths.profile=workstation',
      'publish.enabled=true',
      'publish.idle_minutes=45',
      'paths.peers=/a/archive.db;/b/archive.db',
      'summarize.auto_budget_minutes=3',
      'warmup.mode=off',
      'warmup.timeout_s=30',
    ])
    expect(seen.toasts.length).toBe(1)
    expect(seen.toasts[0]).toContain('saved 7 plugin settings')
    await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
    expect(seen.argv.filter((a) => a.includes('config')).length).toBe(1)
    expect(seen.toasts.length).toBe(1)
  },
)

test('a setting put back to its default removes the key', async ($, on) => {
  const seen = world(on, 'config: saved')
  mock.store(on, { saved_settings: { machine_name: 'workstation', publish_enabled: true } })
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  const set = seen.argv.find((a) => a.includes('config'))
  expect(set?.slice(set.indexOf('config'))).toEqual(['config', 'set', 'paths.profile=', 'publish.enabled=false'])
})

test('settings the binary refuses are reported and tried again next session', { options: { machine_name: 'workstation' } }, async ($, on) => {
  const seen = { n: 0, toasts: [] as string[] }
  on('process.run', (_, e) => {
    if (e.argv.includes('config')) seen.n++
    return { value: { exitCode: 1, stdout: '', stderr: 'config set: not saved: bad value', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('tool.register', () => ({ value: {} }) as never)
  on('command.register', () => ({ value: { command: 'sessions' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.toast', (_, e) => {
    seen.toasts.push(e.text)
    return { value: undefined }
  })
  mock.store(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  expect(seen.n).toBeGreaterThanOrEqual(2)
  expect(seen.toasts.length).toBe(2)
  expect(seen.toasts[0]).toContain('were not saved')
  expect(seen.toasts[0]).toContain('bad value')
})

test('a plaintext archive is announced at most every 30 days', async ($, on) => {
  const seen = world(on, 'db: /x/sessions.db (1.0 MiB)\nencryption: off (plaintext archive)\n')
  const clock = mock.clock(on, { now: Date.parse('2026-01-20T12:00:00Z') })
  mock.store(on)
  const start = () => $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  await start()
  expect(seen.toasts.length).toBe(1)
  expect(seen.toasts[0]).toContain('not encrypted')
  await clock.advance(2 * 86_400_000)
  await start()
  expect(seen.toasts.length).toBe(1)
  await clock.advance(29 * 86_400_000)
  await start()
  expect(seen.toasts.length).toBe(2)
})

test('with the plaintext notice turned off nothing is announced', { options: { warn_plaintext: false } }, async ($, on) => {
  const seen = world(on, 'encryption: off (plaintext archive)\n')
  mock.clock(on, { now: Date.parse('2026-01-20T12:00:00Z') })
  mock.store(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(seen.toasts.length).toBe(0)
})

test('an encrypted archive is not announced', async ($, on) => {
  const seen = world(on, 'encryption: on (key 94d3a7cb, unlocked on this machine)\n')
  mock.clock(on, { now: Date.parse('2026-01-20T12:00:00Z') })
  mock.store(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(seen.toasts.length).toBe(0)
})

test('settings the config file already holds are recorded without a notice', { options: { machine_name: 'workstation' } }, async ($, on) => {
  const seen = world(on, 'config: unchanged\n')
  mock.store(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  expect(seen.argv.filter((a) => a.includes('config')).length).toBe(1)
  expect(seen.toasts.length).toBe(0)
})

test('the model settings at their shown defaults, or emptied, are never written', { options: { embed_model: 'embeddinggemma', summarize_model: ' ' } }, async ($, on) => {
  const seen = world(on, 'config: saved')
  mock.store(on)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  expect(seen.argv.filter((a) => a.includes('config')).length).toBe(0)
})

test('a changed model is saved, and emptying it afterwards saves the default model', { options: { embed_model: 'qwen3-embedding:4b', summarize_model: '' } }, async ($, on) => {
  const seen = world(on, 'config: saved')
  mock.store(on, { saved_settings: { summarize_model: 'qwen3:4b' } })
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: false })
  const set = seen.argv.find((a) => a.includes('config'))
  expect(set?.slice(set.indexOf('config'))).toEqual(['config', 'set', 'embed.model=qwen3-embedding:4b', 'summarize.model=gemma4:e4b'])
})
