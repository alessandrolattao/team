import type { On } from 'claude-code'
import { expect, mock, test } from 'claude-code/testing'

const NOW = 1_800_000_000_000
const START = { cwd: '/repo', surface: null, isInteractive: false } as const
const FOLDER = '/home/u/.local/state/team/sessions/abc-123'
const ALIVE = `${FOLDER}/alive`
// The heartbeat a reader finds before the session's first tick, and the one that tick writes.
const OLD = `${NOW / 1000 - 60}\n`
const NEW = `${NOW / 1000 + 2}\n`
// A temporary file the module writes: beside the file, `<file>.<a UUID>.tmp`.
const TEMPORARY = /^(.+)\.[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.tmp$/

// A move as the module asked for it, and what a reader found at `to` just before and just after it.
type Move = { from: string; to: string; before: string | undefined; after: string | undefined }

// A developer's folder, by path, written the way the engine writes a file: a plain write is not one step, so the
// file it writes holds nothing, then half of the text, then all of it ($.fs.write's own doc: "a reader can find
// the file empty or part written"); a rename is one step. `found` is what a reader of `alive` finds at each of
// those moments, and at each move; a move onto a path in `refused` rejects and changes nothing.
function disk(on: On, refused: string[] = []): { files: Map<string, string>; found: (string | undefined)[]; moves: Move[] } {
  const files = new Map<string, string>([
    [`${FOLDER}/role`, 'dev'],
    [`${FOLDER}/status`, JSON.stringify({ role: 'dev', state: 'working', detail: 'at work' })],
    [ALIVE, OLD],
  ])
  const found: (string | undefined)[] = []
  const moves: Move[] = []
  const look = () => found.push(files.get(ALIVE))
  on('session.id', () => ({ value: 'abc-123' }))
  on('fs.read', (_$, e) => {
    if (e.path.endsWith('/.claude-plugin/plugin.json')) {
      return { value: '{"name":"team","version":"9.9.9"}' }
    }
    const text = files.get(e.path)
    if (text === undefined) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: text }
  })
  on('fs.write', (_$, e) => {
    for (const part of ['', e.text.slice(0, Math.floor(e.text.length / 2)), e.text]) {
      files.set(e.path, part)
      look()
    }
    return { value: undefined }
  })
  on('fs.rename', (_$, e) => {
    const before = files.get(e.to)
    look()
    if (refused.includes(e.to)) {
      return { deny: `EACCES: ${e.to}` }
    }
    files.set(e.to, files.get(e.from) ?? '')
    files.delete(e.from)
    look()
    moves.push({ from: e.from, to: e.to, before, after: files.get(e.to) })
    return { value: undefined }
  })
  on('fs.remove', (_$, e) => {
    files.delete(e.path)
    return { value: undefined }
  })
  on('fs.exists', (_$, e) => ({ value: e.path === START.cwd || files.has(e.path) }))
  on('fs.list', () => ({ value: [] }))
  return { files, found, moves }
}

// What the engine answers beneath the plugins; a developer opens its pane by itself, with no surface here, and
// what it runs (git, gh) fails.
function engine(on: On, logs: string[] = []): void {
  on('session.start', () => ({ cwd: '/repo' }))
  on('ui.log', (_$, e) => {
    logs.push(e.text)
    return { value: undefined }
  })
  on('command.register', () => ({ value: { command: 'team' } }))
  on('session.model', () => ({ value: 'claude-opus-5-5' }))
  on('session.cwd', () => ({ value: '/repo' }))
  on('command.run', () => ({ text: '' }))
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  on('process.run', () => ({ value: { exitCode: 1, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }))
}

// A minute of the module's 2-second ticks in a developer session, the 30 to its next heartbeat: seconds of real time,
// past the kit's default 5000 ms on a busy machine. It gets the time that work takes.
test('a reader of a file the module writes finds the old content until the new one replaces it whole, never the file empty or part written', { timeoutMs: 20000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const { files, found, moves } = disk(on)
  const logs: string[] = []
  engine(on, logs)

  await $.session.start(START)
  // The first tick writes the heartbeat.
  await clock.advance(2000)
  expect(logs).toEqual([])
  expect(files.get(ALIVE)).toBe(NEW)
  // Through every write of the session so far, its own and those of its other files: the old heartbeat, then the new.
  expect(found.filter((text, i) => text !== found[i - 1])).toEqual([OLD, NEW])
  // Between the write of its temporary file and the move the file still holds the old content, the new one after.
  const [first] = moves.filter(move => move.to === ALIVE)
  expect(first?.before).toBe(OLD)
  expect(first?.after).toBe(NEW)
  expect(TEMPORARY.exec(first?.from ?? '')?.[1]).toBe(ALIVE)
  // Every file is written that way, each from a temporary file of its own beside it, and none is left behind.
  expect(moves.length).toBeGreaterThan(1)
  for (const move of moves) {
    expect(TEMPORARY.exec(move.from)?.[1]).toBe(move.to)
  }
  expect([...files.keys()].filter(path => path.endsWith('.tmp'))).toEqual([])

  // A minute later the next heartbeat: a temporary file of its own, never the first one's name.
  await clock.advance(60000)
  const temporaries = moves.filter(move => move.to === ALIVE).map(move => move.from)
  expect(temporaries.length).toBe(2)
  expect(new Set(temporaries).size).toBe(2)
})

test('a write whose move fails leaves the file as it was and takes its temporary file away', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const { files, found } = disk(on, [ALIVE])
  const logs: string[] = []
  engine(on, logs)

  await $.session.start(START)
  await clock.advance(2000)
  // The tick says why, as it does for anything that fails in it.
  expect(logs.length).toBe(1)
  expect(logs[0]).toMatch(/^team: .*\$\.fs\.rename: EACCES: .*\/alive$/)
  expect(files.get(ALIVE)).toBe(OLD)
  expect(found.every(text => text === OLD)).toBe(true)
  expect([...files.keys()].filter(path => path.endsWith('.tmp'))).toEqual([])
})
