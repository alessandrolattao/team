import type { On } from 'claude-code'
import { expect, mock, test, type Engine } from 'claude-code/testing'

import type { Board } from '../types'

const PANE = {
  plugin: 'team',
  component: 'Pane',
  requestId: 'team-board',
  props: {
    title: 'Team',
    isFocused: false,
    bodyColumns: 48,
    placement: 'dock',
    scroll: { offset: 0, bodyRows: 40 },
    view: {},
  },
} as const

const BOARD: Board = {
  repo: 'acme/widgets',
  rows: [
    { id: 'a', label: 'tech lead', role: 'tech-lead', state: 'you', place: '', stage: '', detail: 'Registro come tua regola fissa che le domande per te passano tutte da me?', since: 0 },
    { id: 'b', label: 'dev #318', role: 'dev', state: 'you', place: 'checkout', stage: 'in progress', detail: 'giro vero di #318 sul bucket e su Google Drive, comandi in issue', since: 0 },
    { id: 'd', label: 'tech lead api', role: 'tech-lead', state: 'idle', place: '', stage: '', detail: 'waiting for work', since: 0 },
    // A developer whose work is pushed: its row says the push and its run, as push.sh and main-ci.sh set them.
    { id: 'c', label: 'dev #8', role: 'dev', state: 'working', place: 'worktree 8', stage: 'in review', detail: 'pushed 1a2b3c4 to main, its run green', since: 0 },
  ],
  summary: { checkout: 'dev #318', developers: '2 at work', queue: '0 ready · 5 backlog', ci: 'green', usage5h: { text: '93% · runs out 12:45', alt: '93% · resets 14:00', tone: 'alert' }, usage7d: { text: '11% · lasts', alt: '', tone: 'ok' } },
  dispatcher: { running: false, version: '' },
  mode: 'pr',
  cwdGone: '',
  updated: 0,
}

// The values the module keeps, as the atoms store them: the board with its shape tag, and the newest version
// published ('' when the running one is the newest).
function stored(on: On, newer = '', data: Board = BOARD): void {
  on('state.get', (_$, e) => ({
    value:
      e.key === 'board'
        ? { value: { shape: 'board-6', value: data }, version: 1 }
        : { value: e.key === 'model' ? 'claude-fable-5-2' : e.key === 'effort' ? 'xhigh' : newer, version: 1 },
  }))
}

test('the board groups the agents by state, names on the color of their state', async ($, on) => {
  // As the atom keeps it: a value with its shape tag.
  stored(on)
  on('clock.now', () => ({ value: 120000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /WAITING ON YOU/ }))?.text).toBe('WAITING ON YOU (2)')
  expect((await ui.find({ type: 'Text', text: /^WORKING/ }))?.text).toBe('WORKING (1)')
  const name = await ui.find({ type: 'Text', text: /dev #318/ })
  expect(name?.text).toBe(' dev #318 ')
  expect(name?.props.backgroundColor).toBe('yellow')
  expect((await ui.find({ type: 'Text', text: /pushed 1a2b3c4/ }))?.text).toBe('pushed 1a2b3c4 to main, its run green')
  expect((await ui.find({ type: 'Text', text: /worktree 8 · in review · working/ }))?.text).toContain('worktree 8 · in review · working 2m')
  expect((await ui.find({ type: 'Text', text: /^IDLE/ }))?.text).toBe('IDLE (1)')
  expect((await ui.find({ type: 'Text', text: /tech lead api/ }))?.props.backgroundColor).toBe('green')
  expect((await ui.find({ type: 'Text', text: /checkout · in progress · waiting/ }))?.text).toContain('checkout · in progress · waiting 2m')
  expect((await ui.find({ type: 'Text', text: /idle 2m/ }))?.text).toContain('idle 2m')
  // The title: a dialog titled TEAM, the name centered in its thin inner frame, 2 columns in from each side.
  expect((await ui.find({ type: 'Text', text: /TEAM/ }))?.text).toMatch(/^  ╔═+ TEAM ═+╗$/)
  const titleLine = (await ui.find({ type: 'Text', text: /│ +widgets +│/ }))?.text ?? ''
  expect(titleLine).toMatch(/^  ║ │ +widgets +│ ║▓$/)
  const [, before = '', after = ''] = titleLine.match(/│( +)widgets( +)│/) ?? []
  expect(Math.abs(before.length - after.length)).toBeLessThanOrEqual(1)
  // The summary: SUMMARY in the top border of a window as wide as the pane, a row per item.
  expect((await ui.find({ type: 'Text', text: /SUMMARY/ }))?.text).toMatch(/^  ╔═+ SUMMARY ═+╗$/)
  const usage = (await ui.find({ type: 'Text', text: /usage 7d/ }))?.text ?? ''
  expect(usage).toMatch(/^  ║ usage 7d +11% · lasts +║▓$/)
  // 2 columns of room on each side: 48 less the 2 on the right, which are not drawn.
  expect([...usage].length).toBe(46)
  // The usage tones: red when the window runs out first, green when it lasts.
  expect((await ui.find({ type: 'Text', text: /^93% · runs out 12:45$/ }))?.props.color).toBe('red')
  expect((await ui.find({ type: 'Text', text: /^11% · lasts$/ }))?.props.color).toBe('green')
  // The dispatcher, stopped: in red, inside a control that starts it.
  const stopped = await ui.find({ type: 'Text', text: /^stopped · click to start$/ })
  expect(stopped?.props.color).toBe('red')
  expect(await ui.find({ type: 'Button' })).toBeTruthy()
  // How the repository's issues reach its default branch, as /team:mode recorded it.
  expect((await ui.find({ type: 'Text', text: /║ mode/ }))?.text).toMatch(/║ mode +GitHub Flow +║▓$/)
  // The tech lead's model, by its name, and its effort.
  expect((await ui.find({ type: 'Text', text: /model +Fable 5\.2/ }))?.text).toMatch(/model +Fable 5\.2 \(xhigh\)/)
  // At the foot, the plugin's version centered in the 48 columns.
  const foot = (await ui.find({ type: 'Text', text: /team 9\.9\.9/ }))?.text ?? ''
  expect(foot.trim()).toBe('team 9.9.9')
  expect(foot.length - foot.trimStart().length).toBe(Math.floor((48 - 'team 9.9.9'.length) / 2))
  await ui.unmount()
})

test('in a session not registered as a tech lead the board says it does not know the repository and how to register', async ($, on) => {
  // The board as it starts: no refresh ever wrote a repository.
  stored(on, '', { repo: '', rows: [], summary: null, dispatcher: { running: false, version: '' }, mode: '', cwdGone: '', updated: 0 })
  on('clock.now', () => ({ value: 120000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /does not know/ }))?.text).toBe(
    'This session is not registered as a repository\'s tech lead, so the board does not know its repository. To register it, run /team:tech-lead.',
  )
  expect(await ui.find({ type: 'Text', text: /\.\.\./ })).toBeFalsy()
  expect(await ui.find({ type: 'Text', text: /stopped/ })).toBeFalsy()
  expect(await ui.find({ type: 'Text', text: /No agents at work/ })).toBeFalsy()
  expect(await ui.find({ type: 'Button' })).toBeFalsy()
  await ui.unmount()
})

test('the mode line names Trunk-based, and says how to choose one when none is recorded', async ($, on) => {
  let mode = 'trunk'
  on('state.get', (_$, e) => ({
    value: e.key === 'board' ? { value: { shape: 'board-6', value: { ...BOARD, mode } }, version: 1 } : { value: '', version: 1 },
  }))
  on('clock.now', () => ({ value: 120000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))
  // Wide enough for the name on one line.
  const wide = { ...PANE, props: { ...PANE.props, bodyColumns: 80 } }

  let ui = await $.ui.mount({ ...wide, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ mode/ }))?.text).toMatch(/║ mode +Trunk-based with short-lived branches +║▓$/)
  await ui.unmount()

  mode = ''
  ui = await $.ui.mount({ ...wide, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ mode/ }))?.text).toMatch(/║ mode +not chosen · \/team:mode +║▓$/)
  await ui.unmount()
})

test("a tech lead's board reads the mode its repository recorded, before the dispatcher wrote a summary too", async ($, on) => {
  const clock = mock.clock(on, { now: 1_800_000_000_000 })
  mock.env(on, { HOME: '/home/u' })
  const state = '/home/u/.local/state/team'
  const files = new Map<string, string>([
    ['sessions/abc-123/role', 'tech-lead'],
    ['sessions/abc-123/status', JSON.stringify({ role: 'tech-lead', repo: 'acme/widgets', state: 'idle', detail: 'waiting for work' })],
    ['repos/acme_widgets/mode', 'pr\n'],
  ])
  on('session.id', () => ({ value: 'abc-123' }))
  on('fs.read', (_$, e) => {
    if (e.path.endsWith('/.claude-plugin/plugin.json')) {
      return { value: '{"name":"team","version":"9.9.9"}' }
    }
    const text = files.get(e.path.slice(state.length + 1))
    if (!e.path.startsWith(`${state}/`) || text === undefined) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: text }
  })
  on('fs.write', () => ({ value: undefined }))
  on('fs.rename', () => ({ value: undefined }))
  on('fs.list', () => ({ value: [] }))
  on('session.start', () => ({ cwd: '/repo' }))
  on('session.cwd', () => ({ value: '/repo' }))
  on('session.model', () => ({ value: 'claude-opus-5-5' }))
  on('command.register', () => ({ value: { command: 'team' } }))
  on('command.run', () => ({ text: '' }))
  on('ui.log', () => ({ value: undefined }))
  on('ui.toast', () => ({ value: undefined }))
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  on('process.run', () => ({ value: { exitCode: 1, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }))

  await $.session.start({ cwd: '/repo', surface: null, isInteractive: false })
  await clock.advance(4000)
  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ mode/ }))?.text).toMatch(/║ mode +GitHub Flow +║▓$/)
  expect(await ui.find({ type: 'Text', text: /the dispatcher has not/ })).toBeTruthy()
  await ui.unmount()
})

// A tech lead's board with the summary scripts/dispatch.sh wrote, board.json, drawn 120 columns wide: its checkout line.
async function checkoutLine($: Engine, on: On, written: object): Promise<string> {
  const clock = mock.clock(on, { now: 1_800_000_000_000 })
  mock.env(on, { HOME: '/home/u' })
  const state = '/home/u/.local/state/team'
  const files = new Map<string, string>([
    ['sessions/abc-123/role', 'tech-lead'],
    ['sessions/abc-123/status', JSON.stringify({ role: 'tech-lead', repo: 'acme/widgets', state: 'idle', detail: 'waiting for work' })],
    ['repos/acme_widgets/board.json', JSON.stringify(written)],
  ])
  on('session.id', () => ({ value: 'abc-123' }))
  on('fs.read', (_$, e) => {
    if (e.path.endsWith('/.claude-plugin/plugin.json')) {
      return { value: '{"name":"team","version":"9.9.9"}' }
    }
    const text = files.get(e.path.slice(state.length + 1))
    if (!e.path.startsWith(`${state}/`) || text === undefined) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: text }
  })
  on('fs.write', () => ({ value: undefined }))
  on('fs.rename', () => ({ value: undefined }))
  on('fs.list', () => ({ value: [] }))
  on('session.start', () => ({ cwd: '/repo' }))
  on('session.cwd', () => ({ value: '/repo' }))
  on('session.model', () => ({ value: 'claude-opus-5-5' }))
  on('command.register', () => ({ value: { command: 'team' } }))
  on('command.run', () => ({ text: '' }))
  on('ui.log', () => ({ value: undefined }))
  on('ui.toast', () => ({ value: undefined }))
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  on('process.run', () => ({ value: { exitCode: 1, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }))

  await $.session.start({ cwd: '/repo', surface: null, isInteractive: false })
  await clock.advance(4000)
  const ui = await $.ui.mount({ ...PANE, props: { ...PANE.props, bodyColumns: 120 }, surface: 'terminal' })
  const line = (await ui.find({ type: 'Text', text: /║ checkout/ }))?.text ?? ''
  await ui.unmount()
  return line
}

test("the board's checkout: its holder with its minutes and since when, then the waiting ones with theirs, in the order they would be chosen", async ($, on) => {
  const line = await checkoutLine($, on, { checkout: { holder: 'dev #42 as-is (30m) since 14:05', kept: '', waiting: 'qa #3 (5m), dev #9 (150m)' } })
  expect(line).toMatch(/║ checkout +dev #42 as-is \(30m\) since 14:05 · queued: qa #3 \(5m\), dev #9 \(150m\) +║▓$/)
})

test('the board says whom the free checkout is kept for, and until when', async ($, on) => {
  const line = await checkoutLine($, on, { checkout: { holder: '', kept: 'qa #3 until 14:10', waiting: 'qa #3 (5m), dev #9 (150m)' } })
  expect(line).toMatch(/║ checkout +free, kept for qa #3 until 14:10 · queued: qa #3 \(5m\), dev #9 \(150m\) +║▓$/)
})

test('a free checkout kept for nobody is free', async ($, on) => {
  expect(await checkoutLine($, on, { checkout: { holder: '', kept: '', waiting: '' } })).toMatch(/║ checkout +free +║▓$/)
})

// A tech lead registered from a folder that went away (a worktree removed, a checkout moved): a dispatcher started from
// there never starts, and a restart of the machine does not bring the tech lead back. The user is told, not a log line.
test('a tech lead registered from a folder that is gone: its board says so and how to fix it, and the dispatcher it cannot start is a toast that says why', async ($, on) => {
  const clock = mock.clock(on, { now: 1_800_000_000_000 })
  mock.env(on, { HOME: '/home/u' })
  const state = '/home/u/.local/state/team'
  const files = new Map<string, string>([
    ['sessions/abc-123/role', 'tech-lead'],
    ['sessions/abc-123/cwd', '/home/u/old-name/.claude/worktrees/x\n'],
    ['sessions/abc-123/status', JSON.stringify({ role: 'tech-lead', repo: 'acme/widgets', state: 'idle', detail: 'waiting for work' })],
    ['repos/acme_widgets/mode', 'pr\n'],
  ])
  on('session.id', () => ({ value: 'abc-123' }))
  on('fs.read', (_$, e) => {
    if (e.path.endsWith('/.claude-plugin/plugin.json')) {
      return { value: '{"name":"team","version":"9.9.9"}' }
    }
    const text = files.get(e.path.slice(state.length + 1))
    if (!e.path.startsWith(`${state}/`) || text === undefined) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: text }
  })
  on('fs.exists', (_$, e) => ({ value: !e.path.startsWith('/home/u/old-name') }))
  on('fs.write', () => ({ value: undefined }))
  on('fs.rename', () => ({ value: undefined }))
  on('fs.list', () => ({ value: [] }))
  on('session.start', () => ({ cwd: '/home/u/old-name/.claude/worktrees/x' }))
  on('session.cwd', () => ({ value: '/home/u/old-name/.claude/worktrees/x' }))
  on('session.model', () => ({ value: 'claude-opus-5-5' }))
  on('command.register', () => ({ value: { command: 'team' } }))
  on('command.run', () => ({ text: '' }))
  const logs: string[] = []
  on('ui.log', (_$, e) => {
    logs.push(e.text)
    return { value: undefined }
  })
  const toasts: string[] = []
  on('ui.toast', (_$, e) => {
    toasts.push(e.text)
    return { value: undefined }
  })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  // As the engine answers a process whose folder is gone.
  const runs: string[] = []
  on('process.run', (_$, e) => {
    runs.push(e.argv.join(' '))
    if (e.init?.cwd?.startsWith('/home/u/old-name')) {
      throw new Error("$.process.run(sh) failed to start: ENOENT: no such file or directory, posix_spawn 'sh'")
    }
    return { value: { exitCode: 1, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })

  await $.session.start({ cwd: '/home/u/old-name/.claude/worktrees/x', surface: null, isInteractive: false })
  await clock.advance(4000)
  const fix = "Run /team:tech-lead from the repository's main checkout."
  expect(toasts).toContain(
    `The dispatcher cannot start from the folder this tech lead was registered from, which is gone: /home/u/old-name/.claude/worktrees/x. ${fix}`,
  )
  expect(runs.filter(run => run.endsWith('/scripts/dispatcher.sh start'))).toEqual([])
  expect(logs.filter(line => line.startsWith('dispatcher:'))).toEqual([])
  const ui = await $.ui.mount({ ...PANE, props: { ...PANE.props, bodyColumns: 200 }, surface: 'terminal' })
  const said = await ui.find({ type: 'Text', text: /registered from is gone/ })
  expect(said?.text).toBe(`The folder this tech lead was registered from is gone: /home/u/old-name/.claude/worktrees/x. ${fix}`)
  expect(said?.props.color).toBe('red')
  await ui.unmount()
})

test('a tech lead whose folder is there: no word about it on its board', async ($, on) => {
  stored(on)
  on('clock.now', () => ({ value: 120000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect(await ui.find({ type: 'Text', text: /registered from/ })).toBeFalsy()
  await ui.unmount()
})

test('above 90% a usage line alternates with when the window resets', async ($, on) => {
  stored(on)
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))
  // 124 seconds: the second half of a 4-second step shows the reset instead.
  on('clock.now', () => ({ value: 124000 }))

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /^93% · resets 14:00$/ }))?.props.color).toBe('red')
  expect(await ui.find({ type: 'Text', text: /runs out/ })).toBeFalsy()
  expect((await ui.find({ type: 'Text', text: /^11% · lasts$/ }))?.props.color).toBe('green')
  await ui.unmount()
})

test('a newer version at the foot, and update runs /team:update', async ($, on) => {
  stored(on, '9.9.10')
  on('clock.now', () => ({ value: 120000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))
  on('session.id', () => ({ value: 'abc-123' }))
  on('session.cwd', () => ({ value: '/repo' }))
  on('env.get', () => ({ value: undefined }))
  on('ui.toast', () => ({ value: undefined }))
  const runs: string[] = []
  on('process.run', (_$, e) => {
    runs.push(e.argv.join(' '))
    return { value: { exitCode: 0, stdout: 'update started', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: / · 9\.9\.10 available · $/ }))?.props.color).toBe('yellow')
  await ui.press({ key: 'update' })
  expect(runs.filter(run => run.endsWith('/scripts/update.sh start')).length).toBe(1)
  await ui.unmount()
})
