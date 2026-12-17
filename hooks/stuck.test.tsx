import type { On, SessionCompactResult } from 'claude-code'
import { expect, mock, test, type Engine } from 'claude-code/testing'

// 2027-01-15T08:00:00Z, in milliseconds and in seconds.
const NOW = 1_800_000_000_000
const NOW_S = NOW / 1000
const START = { cwd: '/repo', surface: null, isInteractive: false } as const
const TRANSCRIPT = '/home/u/.claude/projects/-repo/abc-123.jsonl'

// A session's world as the module reads it: its folder's files by name, which the module writes too, and its
// transcript, one JSON object per line, read whole or by range. With no transcript, the session keeps none
// here. Each process the module runs is recorded, its command line joined by spaces, and succeeds; so is each
// prompt the module submits, and each compaction of the session, which answers as `compact` says.
type World = {
  files: Map<string, string>
  transcript: { lines: object[] }
  runs: string[]
  logs: string[]
  prompts: string[]
  compactions: number
  compact: () => SessionCompactResult
}

function world(on: On, seed: Record<string, string>, transcript: object[] | null = []): World {
  const files = new Map(Object.entries(seed))
  const written = { lines: transcript ?? [] }
  const runs: string[] = []
  const logs: string[] = []
  const prompts: string[] = []
  const w: World = { files, transcript: written, runs, logs, prompts, compactions: 0, compact: () => ({ messages: [{ role: 'user', text: 'The summary.', toolUses: [] }] }) }
  const text = () => new TextEncoder().encode(written.lines.map(line => `${JSON.stringify(line)}\n`).join(''))
  const name = (path: string) => path.slice(path.lastIndexOf('/') + 1)
  mock.env(on, { HOME: '/home/u' })
  on('session.id', () => ({ value: 'abc-123' }))
  on('session.info', () => ({ value: { transcriptPath: transcript === null ? '' : TRANSCRIPT } }))
  on('fs.stat', (_$, e) => {
    if (e.path !== TRANSCRIPT || transcript === null) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: { kind: 'file' as const, size: text().length, mtimeMs: 0, isLink: false } }
  })
  on('fs.read', (_$, e) => {
    if (e.path === TRANSCRIPT && transcript !== null) {
      const bytes = text()
      const offset = e.offset ?? 0
      return { value: new TextDecoder().decode(bytes.slice(offset, offset + (e.length ?? bytes.length))) }
    }
    const found = files.get(name(e.path))
    if (found === undefined) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: found }
  })
  on('fs.write', (_$, e) => {
    files.set(name(e.path), e.text)
    return { value: undefined }
  })
  on('fs.rename', (_$, e) => {
    files.set(name(e.to), files.get(name(e.from)) ?? '')
    files.delete(name(e.from))
    return { value: undefined }
  })
  on('fs.exists', (_$, e) => ({ value: e.path === START.cwd || files.has(name(e.path)) }))
  on('fs.list', () => ({ value: [] }))
  on('session.start', () => ({ cwd: '/repo' }))
  on('session.cwd', () => ({ value: '/repo' }))
  on('session.model', () => ({ value: 'claude-opus-5-5' }))
  on('command.register', () => ({ value: { command: 'team' } }))
  on('command.run', () => ({ text: '' }))
  on('ui.log', (_$, e) => {
    logs.push(JSON.stringify(e))
    return { value: undefined }
  })
  on('ui.toast', () => ({ value: undefined }))
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  on('http.fetch', () => ({ value: { status: 200, ok: true, headers: {}, text: JSON.stringify({ name: 'team', version: '9.9.9' }) } }))
  on('process.run', (_$, e) => {
    runs.push(e.argv.join(' '))
    return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('prompt.submit', (_$, e) => {
    prompts.push(e.text)
    return { text: e.text }
  })
  on('session.compact', () => {
    w.compactions++
    return w.compact()
  })
  on('turn.start', (_$, e) => ({ turnId: e.turnId }))
  on('turn.complete', () => ({ text: '' }))
  on('classic.Stop', () => ({}))
  return w
}

// A developer at work, as team role and its last turn left it.
function developer(): Record<string, string> {
  return { role: 'dev', status: JSON.stringify({ role: 'dev', repo: 'acme/shop', issue: 42, state: 'working', detail: 'at work', since: NOW_S - 600 }) }
}

function statusOf(w: World): { state?: string; detail?: string; since?: number } {
  return JSON.parse(w.files.get('status') ?? '{}') as { state?: string; detail?: string; since?: number }
}

// A turn of the main loop that ends on an error.
async function failingTurn($: Engine): Promise<void> {
  await $.turn.start({ text: '', turnId: 't0' })
  await $.turn.complete({ answer: '', durationMs: 1000, isAborted: false, turnId: 't0', reason: 'error' })
}

// The entries Claude Code writes for a reply, and for an API error: the error as its last assistant entry, at
// `at` (seconds), with its text, then its bookkeeping. The context limit is the error `invalid_request` on
// "Prompt is too long".
const reply = (at: number) => ({ type: 'assistant', timestamp: new Date(at * 1000).toISOString(), message: { role: 'assistant', content: [{ type: 'text', text: 'Fatto.' }] } })
const apiError = (error: string, at: number, text = 'API Error') => [
  { type: 'assistant', timestamp: new Date(at * 1000).toISOString(), isApiErrorMessage: true, error, message: { role: 'assistant', content: [{ type: 'text', text }] } },
  { type: 'cost-state' },
  { type: 'last-prompt' },
]
const contextLimit = (at: number) => apiError('invalid_request', at, 'Prompt is too long')

// A turn of the main loop that stops, Claude Code saying which background work is in flight then.
async function stoppingTurn($: Engine, turnId: string, tasks: { id: string; type: string; status: string; description: string }[]): Promise<void> {
  await $.turn.start({ text: '', turnId })
  await $.classic.Stop({ stop_hook_active: false, background_tasks: tasks })
  await $.turn.complete({ answer: 'Fatto.', durationMs: 1000, isAborted: false, turnId, reason: 'answer' })
}

test('a developer silent for 20 minutes with nothing to wait for turns stuck, saying how long it has been silent', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const w = world(on, developer())

  await $.session.start(START)
  // Its last turn ended 19 minutes ago: not yet.
  w.files.set('idle', `${NOW_S - 19 * 60}\n`)
  await clock.advance(3000)
  expect(statusOf(w).state).toBe('working')
  // A minute later, past 20 minutes.
  await clock.advance(60000)
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'silent for 20m with nothing to wait for' })
})

for (const [error, detail] of [['rate_limit', 'usage limit'], ['server_error', 'API error'], ['authentication_failed', 'API error'], ['invalid_request', 'API error']] as const) {
  test(`a turn that ended on an error the transcript records as ${error}: stuck, ${detail}`, async ($, on) => {
    mock.clock(on, { now: NOW })
    const w = world(on, developer(), [reply(NOW_S - 300), ...apiError(error, NOW_S)])

    await $.session.start(START)
    await failingTurn($)
    expect(statusOf(w)).toMatchObject({ state: 'stuck', detail })
  })
}

for (const status of ['running', 'pending'] as const) {
  test(`an agent silent for 20 minutes with background work ${status} at its last stop is not stuck, until a stop says none is in flight`, { timeoutMs: 30000 }, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    const w = world(on, { ...developer(), status: JSON.stringify({ role: 'dev', repo: 'acme/shop', issue: 42, state: 'working', detail: 'at work', stage: 'testing', since: NOW_S - 600 }) })

    await $.session.start(START)
    await stoppingTurn($, 't0', [
      { id: 'b1', type: 'shell', status, description: 'go test ./...' },
      { id: 'b2', type: 'shell', status: 'completed', description: 'go vet ./...' },
    ])
    // Its last turn ended 21 minutes ago, its background work still in flight: working, in its stage.
    w.files.set('idle', `${NOW_S - 21 * 60}\n`)
    await clock.advance(63000)
    expect(statusOf(w)).toMatchObject({ state: 'working', detail: 'at work', stage: 'testing' })
    // Its work over, it is woken, and that turn's stop says none is in flight: silent 20 minutes after it, stuck.
    await stoppingTurn($, 't1', [{ id: 'b1', type: 'shell', status: 'completed', description: 'go test ./...' }])
    w.files.set('idle', `${Math.floor(clock.now() / 1000) - 21 * 60}\n`)
    await clock.advance(63000)
    expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'silent for 21m with nothing to wait for' })
  })
}

test('a turn that ends with no stop, as one the user interrupts, keeps no background work of an earlier stop', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const w = world(on, developer())

  await $.session.start(START)
  await stoppingTurn($, 't0', [{ id: 'b1', type: 'shell', status: 'running', description: 'go test ./...' }])
  await $.turn.start({ text: '', turnId: 't1' })
  await $.turn.complete({ answer: '', durationMs: 1000, isAborted: true, turnId: 't1', reason: 'aborted' })
  w.files.set('idle', `${NOW_S - 21 * 60}\n`)
  await clock.advance(63000)
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'silent for 22m with nothing to wait for' })
})

// The wake names no role file: the compaction's SessionStart hook (team hook compacted) points the session back to it.
test('an agent whose turn ends on "Prompt is too long" is compacted, then woken to go on, once', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const w = world(on, developer(), [reply(NOW_S - 300), ...contextLimit(NOW_S)])

  await $.session.start(START)
  await failingTurn($)
  expect(statusOf(w)).toMatchObject({ state: 'working', detail: 'compacting its context' })
  // Compacted once the turn has been over a few seconds, as a wake waits.
  expect(w.compactions).toBe(0)
  await clock.advance(6000)
  expect(w.compactions).toBe(1)
  expect(w.prompts).toEqual(['Your context was compacted: go on where you stopped.'])
  expect(statusOf(w)).toMatchObject({ state: 'working', detail: 'at work' })
  await clock.advance(10000)
  expect(w.compactions).toBe(1)
  expect(w.prompts.length).toBe(1)
})

// A compaction that rejects gives the rejection's reason, here the one the test kit gives for the compaction
// that failed beneath it.
for (const [how, compact, detail] of [
  ['rejects', () => { throw new Error('the summary request failed') }, /^context limit reached: the compaction failed \(.+\)$/],
  ['is vetoed by a hook', () => ({ skip: 'blocked by a PreCompact hook' }), /^context limit reached: the compaction failed \(blocked by a PreCompact hook\)$/],
] as const) {
  test(`an agent whose compaction ${how} is stuck on the context limit, saying why, and is not woken`, { timeoutMs: 30000 }, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    const w = world(on, developer(), [reply(NOW_S - 300), ...contextLimit(NOW_S)])
    w.compact = compact

    await $.session.start(START)
    await failingTurn($)
    await clock.advance(6000)
    expect(w.compactions).toBe(1)
    expect(statusOf(w).state).toBe('stuck')
    expect(statusOf(w).detail).toMatch(detail)
    expect(w.prompts).toEqual([])
    await clock.advance(10000)
    expect(w.compactions).toBe(1)
  })
}

test('a tech lead whose turn ends on "Prompt is too long" is left as it is: not compacted, an API error', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const w = world(on, { role: 'tech-lead', status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'working', since: NOW_S - 600 }) }, [reply(NOW_S - 300), ...contextLimit(NOW_S)])

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(6000)
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'API error' })
  expect(w.compactions).toBe(0)
})

test('an error not recorded yet at the turn\'s end is read at a later tick, once Claude Code has written it', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const w = world(on, developer(), [reply(NOW_S - 300)])

  await $.session.start(START)
  await failingTurn($)
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'API error or usage limit' })
  await clock.advance(4000)
  expect(statusOf(w).detail).toBe('API error or usage limit')
  w.transcript.lines.push(...apiError('rate_limit', NOW_S + 5))
  await clock.advance(4000)
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'usage limit' })
})

test('an API error recorded long before the failure is not its own: with none of its own 2 minutes after it, an API error', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const w = world(on, developer(), [reply(NOW_S - 900), ...apiError('rate_limit', NOW_S - 600)])

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(110000)
  expect(statusOf(w).detail).toBe('API error or usage limit')
  await clock.advance(14000)
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'API error' })
})

test('a session that keeps no transcript here: 2 minutes after the failure, an API error', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const w = world(on, developer(), null)

  await $.session.start(START)
  await failingTurn($)
  expect(statusOf(w).detail).toBe('API error or usage limit')
  await clock.advance(124000)
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'API error' })
})

test('a refusal is told as it is, with no read of the transcript', async ($, on) => {
  mock.clock(on, { now: NOW })
  const w = world(on, developer(), [...apiError('rate_limit', NOW_S)])

  await $.session.start(START)
  await $.turn.start({ text: '', turnId: 't0' })
  await $.turn.complete({ answer: '', durationMs: 1000, isAborted: false, turnId: 't0', reason: 'refusal', refusal: { category: null, explanation: null } })
  expect(statusOf(w)).toMatchObject({ state: 'stuck', detail: 'the model refused' })
})

// A tech lead's transcript: the tech lead's skill invoked at its start, the name the plugin gave it, appended again
// as the conversation goes on.
const skill = { type: 'user', message: { role: 'user', content: '<command-message>team:tech-lead</command-message>\n<command-name>/team:tech-lead</command-name>' } }
const titled = (title: string) => ({ type: 'custom-title', customTitle: title, sessionId: 'abc-123' })
const talk = (n: number) => Array.from({ length: n }, (_, i) => ({ type: 'user', message: { role: 'user', content: `messaggio ${i} ${'x'.repeat(400)}` } }))

const REGISTER = 'team role abc-123 tech-lead'

for (const [what, lines] of [
  ['the name the plugin gives a tech lead', [titled('shop · tech lead'), ...talk(3)]],
  ['the tech lead\'s skill, invoked at its start, far before its end', [skill, ...talk(1000)]],
] as const) {
  test(`a session with no record of the plugin whose transcript holds ${what} registers again as the tech lead`, async ($, on) => {
    mock.clock(on, { now: NOW })
    const w = world(on, {}, [...lines])

    await $.session.start(START)
    expect(w.runs.filter(run => run === REGISTER)).toEqual([REGISTER])
  })
}

for (const [what, lines] of [
  ['a name the plugin gives a tech lead, then a developer\'s as its last one', [titled('shop · tech lead'), titled('shop · dev #42 · in progress · Fix it')]],
  ['the skill named in its conversation', [{ type: 'user', message: { role: 'user', content: 'Run <command-name>/team:tech-lead</command-name> later' } }]],
  ['neither', talk(3)],
] as const) {
  test(`a session with no record of the plugin whose transcript holds ${what} does not register`, async ($, on) => {
    mock.clock(on, { now: NOW })
    const w = world(on, {}, [...lines])

    await $.session.start(START)
    expect(w.runs.filter(run => run.startsWith('team role'))).toEqual([])
  })
}

test('a tech lead with its record of the plugin does not register again', async ($, on) => {
  mock.clock(on, { now: NOW })
  const w = world(on, { role: 'tech-lead', status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', since: NOW_S }) }, [skill, titled('shop · tech lead')])

  await $.session.start(START)
  expect(w.runs.filter(run => run.startsWith('team role'))).toEqual([])
})

test('a session that keeps no transcript here does not register', async ($, on) => {
  mock.clock(on, { now: NOW })
  const w = world(on, {}, null)

  await $.session.start(START)
  expect(w.runs.filter(run => run.startsWith('team role'))).toEqual([])
  expect(w.logs).toEqual([])
})
