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

// The time the boards below are drawn at, in seconds.
const NOW = 1_800_003_600
const ago = (minutes: number) => NOW - minutes * 60

// The board of the issue's sketch: this machine's tech lead and developer, and the agents of the other machines.
const BOARD: Board = {
  repo: 'acme/widgets',
  rows: [
    { id: 'a', label: 'tech lead', role: 'tech-lead', state: 'you', stage: '', detail: '', since: ago(4), machine: 'fedora-1a2b' },
    { id: 'b', label: 'dev #283', role: 'dev', state: 'working', stage: 'in progress', detail: '', since: ago(18), machine: 'fedora-1a2b' },
    { id: 'c', label: 'dev #284', role: 'dev', state: 'others', stage: 'testing', detail: '', since: ago(3), machine: 'ryzen-7c1e' },
    { id: 'd', label: 'dev #286', role: 'dev', state: 'working', stage: 'testing', detail: '', since: ago(31), machine: 'ryzen-7c1e' },
    { id: 'e', label: 'review #280', role: 'review', state: 'working', stage: 'code review', detail: '', since: ago(6), machine: 'ryzen-7c1e' },
    { id: 'f', label: 'qa #279', role: 'qa', state: 'stuck', stage: 'QA', detail: 'session ended', since: ago(22), machine: 'thinkpad-x1' },
  ],
  summary: { developers: '3 at work', queue: '1 ready · 3 backlog · next #285', ci: 'no runs', usage5h: { text: '93% · runs out 12:45', alt: '93% · resets 14:00', tone: 'alert' }, usage7d: { text: '11% · lasts', alt: '', tone: 'ok' } },
  cluster: {
    running: true,
    machines: [
      { name: 'fedora-1a2b', status: 'on', since: ago(300), here: true, scheduler: true, cpu: 41.3, ram: 62, gpu: null, vram: null, issues: ['#283'], checkout: { holder: '', queue: [] }, trust: '' },
      { name: 'nuc-9f30', status: 'gone', since: ago(12), here: false, scheduler: false, cpu: 9, ram: 30, gpu: 50, vram: 50, issues: ['#281'], checkout: { holder: 'dev #281', queue: [] }, trust: '' },
      { name: 'ryzen-7c1e', status: 'on', since: ago(60), here: false, scheduler: false, cpu: 78.4, ram: 85.2, gpu: 63.6, vram: 30.2, issues: ['#280', '#284', '#286'], checkout: { holder: 'dev #286', queue: ['dev #284'] }, trust: '' },
      { name: 'thinkpad-x1', status: 'paused', since: ago(5), here: false, scheduler: false, cpu: 12, ram: 40, gpu: 7.4, vram: null, issues: ['#279'], checkout: { holder: 'qa #279', queue: [] }, trust: '' },
    ],
  },
  cwdGone: '',
  updated: 0,
}

// The values the module keeps, as the atoms store them: the board with its shape tag, and the newest version
// published ('' when the running one is the newest).
function stored(on: On, newer = '', data: Board = BOARD): void {
  on('state.get', (_$, e) => ({
    value:
      e.key === 'board'
        ? { value: { shape: 'board-11', value: data }, version: 1 }
        : { value: e.key === 'model' ? 'claude-fable-5-2' : e.key === 'effort' ? 'xhigh' : newer, version: 1 },
  }))
}

// A Text's own Texts, at any depth.
type Drawn = { type: string; children: unknown[] }
const textsIn = (element: Drawn): number =>
  element.children.reduce<number>((n, child) => (typeof child === 'object' && child !== null ? n + ((child as Drawn).type === 'Text' ? 1 : 0) + textsIn(child as Drawn) : n), 0)

// A mounted board's texts, in the order drawn: each outermost Text whole (a dialog's row), the Texts inside it
// left out. The two Texts of an agent's line, its name and the rest, come one after the other.
async function linesOf(ui: { findAll: (query: { type: string }) => Promise<(Drawn & { text: string })[]> }): Promise<string[]> {
  const texts = await ui.findAll({ type: 'Text' })
  const lines: string[] = []
  for (let i = 0; i < texts.length; i++) {
    const text = texts[i]
    if (text !== undefined) {
      lines.push(text.text)
      i += textsIn(text)
    }
  }
  return lines
}

// The rows of one of the board's dialogs, by its title: what is inside its frame, trailing spaces cut. A row
// holding a control is drawn in a row of its parts, not one Text: it is not among them.
function dialog(lines: string[], title: string): string[] {
  const top = lines.findIndex(line => new RegExp(`^  ╔═+ ${title} ═+╗$`).test(line))
  const rows: string[] = []
  for (const line of lines.slice(top + 1)) {
    const inside = line.match(/^  ║ (.*) ║▓$/)
    if (!inside) {
      break
    }
    rows.push((inside[1] ?? '').trimEnd())
  }
  return rows
}

test('one line per agent, grouped by state: its name on the color of its state, its stage, how long it has been in its state, its machine, what a stuck one is stuck on', async ($, on) => {
  stored(on)
  on('clock.now', () => ({ value: NOW * 1000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /WAITING ON YOU/ }))?.text).toBe('WAITING ON YOU (1)')
  expect((await ui.find({ type: 'Text', text: /^WORKING/ }))?.text).toBe('WORKING (3)')
  expect((await ui.find({ type: 'Text', text: /^WAITING ON OTHERS/ }))?.text).toBe('WAITING ON OTHERS (1)')
  expect((await ui.find({ type: 'Text', text: /^STUCK/ }))?.text).toBe('STUCK (1)')
  const name = await ui.find({ type: 'Text', text: /dev #283/ })
  expect(name?.text).toBe(' dev #283 ')
  expect(name?.props.backgroundColor).toBe('cyan')
  expect((await ui.find({ type: 'Text', text: /qa #279/ }))?.props.backgroundColor).toBe('red')
  // Each name, then its line: the columns line up across the groups, as in the sketch, one column in from the
  // pane's side.
  const lines = await linesOf(ui)
  const after = (label: string) => {
    const i = lines.indexOf(` ${label} `)
    return `${lines[i]}${lines[i + 1]}`
  }
  expect(after('tech lead')).toBe(' tech lead                   4m  fedora-1a2b')
  expect(after('dev #283')).toBe(' dev #283      in progress  18m  fedora-1a2b')
  expect(after('dev #286')).toBe(' dev #286      testing      31m  ryzen-7c1e')
  expect(after('review #280')).toBe(' review #280   code review   6m  ryzen-7c1e')
  expect(after('dev #284')).toBe(' dev #284      testing       3m  ryzen-7c1e')
  expect(after('qa #279')).toBe(' qa #279       QA           22m  thinkpad-x1  session ended')
  // The groups in their order, the agents in theirs.
  const order = ['WAITING ON YOU (1)', ' tech lead ', 'WORKING (3)', ' dev #283 ', ' dev #286 ', ' review #280 ', 'WAITING ON OTHERS (1)', ' dev #284 ', 'STUCK (1)', ' qa #279 ']
  expect(order.map(line => lines.indexOf(line))).toEqual([...order.map(line => lines.indexOf(line))].sort((a, b) => a - b))
  // No line of what it does, and no word of a verb or a place.
  expect(await ui.find({ type: 'Text', text: /working \d|waiting \d|worktree/ })).toBeFalsy()
  // The title: a dialog titled TEAM, the name centered in its thin inner frame, 2 columns in from each side.
  expect((await ui.find({ type: 'Text', text: /TEAM/ }))?.text).toMatch(/^  ╔═+ TEAM ═+╗$/)
  const titleLine = (await ui.find({ type: 'Text', text: /│ +widgets +│/ }))?.text ?? ''
  expect(titleLine).toMatch(/^  ║ │ +widgets +│ ║▓$/)
  const [, before = '', afterName = ''] = titleLine.match(/│( +)widgets( +)│/) ?? []
  expect(Math.abs(before.length - afterName.length)).toBeLessThanOrEqual(1)
  // At the foot, the plugin's version centered in the 48 columns.
  const foot = (await ui.find({ type: 'Text', text: /team 9\.9\.9/ }))?.text ?? ''
  expect(foot.trim()).toBe('team 9.9.9')
  expect(foot.length - foot.trimStart().length).toBe(Math.floor((48 - 'team 9.9.9'.length) / 2))
  await ui.unmount()
})

test('the CLUSTER box, between the agents and the summary: one entry per machine, its name in the label column, on green, paused yellow, gone red', async ($, on) => {
  stored(on)
  on('clock.now', () => ({ value: NOW * 1000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  const lines = await linesOf(ui)
  const top = lines.findIndex(line => /^  ╔═+ CLUSTER ═+╗$/.test(line))
  expect(top).toBeGreaterThan(lines.indexOf(' qa #279 '))
  expect(top).toBeLessThan(lines.findIndex(line => /^  ╔═+ SUMMARY ═+╗$/.test(line)))
  // Each machine's parts on fixed lines, in this order: its status and since when (none for on), here and
  // scheduler; its CPU and RAM, then its GPU and VRAM for a machine with a GPU (its GPU alone for an Intel one,
  // without video memory of its own), none for a gone machine; this repository's issues on it, being finished on a
  // paused one, kept by a gone one; its checkout, holder and queue, none for a gone machine. A line longer than the
  // box breaks between its parts.
  expect(dialog(lines, 'CLUSTER')).toEqual([
    'fedora-1a2b on · here · scheduler',
    '            CPU 41% · RAM 62%',
    '            #283',
    '            checkout free',
    'nuc-9f30    gone 12m',
    '            keeps #281',
    'ryzen-7c1e  on',
    '            CPU 78% · RAM 85% ·',
    '            GPU 64% · VRAM 30%',
    '            #280 #284 #286',
    '            checkout dev #286 ·',
    '            queued: dev #284',
    'thinkpad-x1 paused 5m',
    '            CPU 12% · RAM 40% · GPU 7%',
    '            finishing #279',
    '            checkout qa #279',
  ])
  // As wide as the summary: 2 columns of room on each side.
  expect([...(lines[top] ?? '')].length).toBe(45)
  expect((await ui.findAll({ type: 'Text', text: /^on$/ })).map(text => text.props.color)).toEqual(['green', 'green'])
  expect((await ui.find({ type: 'Text', text: /^paused 5m$/ }))?.props.color).toBe('yellow')
  expect((await ui.find({ type: 'Text', text: /^gone 12m$/ }))?.props.color).toBe('red')
  // The machines' names in the label column, dim as the summary's labels.
  expect((await ui.find({ type: 'Text', text: /^ryzen-7c1e +$/ }))?.props.dimColor).toBe(true)
  await ui.unmount()
  // In a wide pane, the same lines: none joins another, and the load's and the checkout's no longer break.
  const wide = await $.ui.mount({ ...PANE, props: { ...PANE.props, bodyColumns: 100 }, surface: 'terminal' })
  expect(dialog(await linesOf(wide), 'CLUSTER').slice(6, 10)).toEqual([
    'ryzen-7c1e  on',
    '            CPU 78% · RAM 85% · GPU 64% · VRAM 30%',
    '            #280 #284 #286',
    '            checkout dev #286 · queued: dev #284',
  ])
  await wide.unmount()
})

test('the SUMMARY has no dispatcher row and no checkout row: the rest of it as before', async ($, on) => {
  stored(on)
  on('clock.now', () => ({ value: NOW * 1000 }))
  on('fs.read', () => ({ value: '{"name":"team","version":"9.9.9"}' }))

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  const rows = dialog(await linesOf(ui), 'SUMMARY')
  const labels = rows.map(row => row.slice(0, 11).trim()).filter(label => label !== '')
  expect(labels).toEqual(['developers', 'queue', 'main CI', 'model', 'usage 5h', 'usage 7d'])
  expect(await ui.find({ type: 'Text', text: /dispatcher/ })).toBeFalsy()
  expect(await ui.find({ type: 'Text', text: /║ checkout/ })).toBeFalsy()
  const usage = (await ui.find({ type: 'Text', text: /usage 7d/ }))?.text ?? ''
  expect(usage).toMatch(/^  ║ usage 7d +11% · lasts +║▓$/)
  // 2 columns of room on each side: 48 less the 2 on the right, which are not drawn.
  expect([...usage].length).toBe(46)
  // The usage tones: red when the window runs out first, green when it lasts.
  expect((await ui.find({ type: 'Text', text: /^93% · runs out 12:45$/ }))?.props.color).toBe('red')
  expect((await ui.find({ type: 'Text', text: /^11% · lasts$/ }))?.props.color).toBe('green')
  // The tech lead's model, by its name, and its effort.
  expect((await ui.find({ type: 'Text', text: /model +Fable 5\.2/ }))?.text).toMatch(/model +Fable 5\.2 \(xhigh\)/)
  // No control: the daemon runs.
  expect(await ui.find({ type: 'Button' })).toBeFalsy()
  await ui.unmount()
})

test('while the daemon does not run, CLUSTER is one red row, a control that starts it', async ($, on) => {
  stored(on, '', { ...BOARD, cluster: { running: false, machines: [] } })
  on('clock.now', () => ({ value: NOW * 1000 }))
  on('fs.read', (_$, e) => {
    if (e.path.endsWith('/.claude-plugin/plugin.json')) {
      return { value: '{"name":"team","version":"9.9.9"}' }
    }
    throw new Error(`ENOENT: ${e.path}`)
  })
  on('session.id', () => ({ value: 'abc-123' }))
  on('session.cwd', () => ({ value: '/repo' }))
  on('env.get', () => ({ value: undefined }))
  on('ui.toast', () => ({ value: undefined }))
  const runs: string[] = []
  on('process.run', (_$, e) => {
    runs.push(e.argv.join(' '))
    return { value: { exitCode: 0, stdout: 'the daemon runs', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  // Inside the CLUSTER dialog, its one row: a control.
  const lines = await linesOf(ui)
  const top = lines.findIndex(line => /^  ╔═+ CLUSTER ═+╗$/.test(line))
  // 48 columns: 39 inside the frame, the 31 of the row and 8 more.
  expect(lines.slice(top + 1, top + 7)).toEqual(['  ', '║ ', 'daemon stopped · click to start', ' '.repeat(8), ' ║', '▓'])
  expect(lines[top + 7]).toMatch(/^  ╚═+╝▓$/)
  const row = await ui.find({ type: 'Text', text: /^daemon stopped · click to start$/ })
  expect(row?.props.color).toBe('red')
  const control = await ui.find({ type: 'Button', text: /daemon stopped/ })
  expect(control).toBeTruthy()
  await ui.press({ key: control?.key ?? '' })
  expect(runs.filter(run => run === 'team daemon start').length).toBe(1)
  await ui.unmount()
})

test('in a session not registered as a tech lead the board says it does not know the repository and how to register', async ($, on) => {
  // The board as it starts: no refresh ever wrote a repository.
  stored(on, '', { repo: '', rows: [], summary: null, cluster: { running: false, machines: [] }, cwdGone: '', updated: 0 })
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

test("a tech lead's board before the dispatcher wrote a summary says so, with no mode line", async ($, on) => {
  const clock = mock.clock(on, { now: 1_800_000_000_000 })
  mock.env(on, { HOME: '/home/u' })
  const state = '/home/u/.local/state/team'
  const files = new Map<string, string>([
    ['sessions/abc-123/role', 'tech-lead'],
    ['sessions/abc-123/status', JSON.stringify({ role: 'tech-lead', repo: 'acme/widgets', state: 'idle', detail: 'waiting for work' })],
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
  expect(await ui.find({ type: 'Text', text: /the dispatcher has not/ })).toBeTruthy()
  expect(await ui.find({ type: 'Text', text: /║ mode/ })).toBeFalsy()
  await ui.unmount()
})

// The cluster as the daemon writes it, cluster.json: the machines of the sketch, written at <updated>, this
// repository's sessions on each (a stuck one with what it is stuck on), a tech lead on another machine too, a
// session of another repository, a GPU on
// three of them (one gone, one an Intel GPU without video memory), and a machine without workspace trust on this
// repository and another one.
function clusterFile(updated: number): string {
  const session = (role: string, issue: string, state: string, stage: string, minutes: number, detail?: string) => ({ role, issue, state, stage, since: ago(minutes), detail })
  return JSON.stringify({
    updated,
    here: 'fedora-1a2b',
    scheduler: 'fedora-1a2b',
    members: [
      {
        machine: 'fedora-1a2b', peer: 'p1', status: 'on', since: ago(300), here: true, scheduler: true,
        presence: { cpu: 41.3, ram: 62, repos: [{ repo: 'acme/widgets', tech_lead: true, sessions: [{ role: 'tech-lead', state: 'idle' }, session('dev', '283', 'working', 'in progress', 18)], checkout: {} }] },
      },
      {
        machine: 'nuc-9f30', peer: 'p4', status: 'gone', since: ago(12),
        presence: { cpu: 9, ram: 30, gpu: 50, vram: 50, repos: [{ repo: 'acme/widgets', sessions: [session('dev', '281', 'working', 'testing', 40)], checkout: { holder: 'dev #281' } }] },
      },
      {
        machine: 'ryzen-7c1e', peer: 'p2', status: 'on', since: ago(60),
        presence: {
          cpu: 78.4, ram: 85.2, gpu: 63.6, vram: 30.2,
          repos: [
            { repo: 'acme/other', sessions: [session('dev', '9', 'working', 'testing', 1)], checkout: {} },
            {
              repo: 'Acme/Widgets', tech_lead: true,
              sessions: [{ role: 'tech-lead', state: 'you', since: ago(2) }, session('dev', '286', 'working', 'testing', 31), session('review', '280', 'working', 'code review', 6), session('dev', '284', 'others', 'testing', 3)],
              checkout: { holder: 'dev #286', queue: ['dev #284'] },
            },
          ],
        },
      },
      {
        machine: 'thinkpad-x1', peer: 'p3', status: 'paused', since: ago(5),
        presence: { cpu: 12, ram: 40, gpu: 7.4, repos: [{ repo: 'acme/widgets', sessions: [session('qa', '279', 'stuck', 'QA', 22, 'session ended')], checkout: { holder: 'qa #279' } }] },
      },
      // No workspace trust on this repository, nor on another one: the command for this one only.
      {
        machine: 'x1-carbon', peer: 'p6', status: 'on', since: ago(30),
        presence: { cpu: 3, ram: 20, repos: [] },
        no_trust: [
          { repo: 'acme/other', command: 'cd /src/other && claude' },
          { repo: 'Acme/Widgets', command: '[ -d /src/widgets ] || git clone git@github.com:acme/widgets.git /src/widgets; cd /src/widgets && CLAUDE_CONFIG_DIR=~/.claude-acme claude' },
        ],
      },
      // On the members list, never heard.
      { machine: 'zed-0001', peer: 'p5', status: 'gone' },
    ],
  })
}

// A tech lead's board as its refresh draws it from these files of the state folder, 48 columns wide: its lines.
async function refreshed($: Engine, on: On, written: Record<string, string>): Promise<string[]> {
  const clock = mock.clock(on, { now: (NOW - 4) * 1000 })
  mock.env(on, { HOME: '/home/u' })
  const state = '/home/u/.local/state/team'
  const files = new Map<string, string>([
    ['sessions/abc-123/role', 'tech-lead'],
    ['sessions/abc-123/status', JSON.stringify({ role: 'tech-lead', repo: 'acme/widgets', state: 'idle', detail: 'waiting for work', since: ago(9) })],
    ['sessions/dev-283/status', JSON.stringify({ role: 'dev', repo: 'acme/widgets', issue: 283, state: 'working', stage: 'in progress', since: ago(18), place: 'worktree 283', detail: 'at work' })],
    ...Object.entries(written),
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
  on('fs.list', (_$, e) => ({
    value: e.path === `${state}/sessions` ? ['abc-123', 'dev-283'].map(name => ({ name, kind: 'dir' as const, size: 0, mtimeMs: 0, isLink: false })) : [],
  }))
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
  const lines = await linesOf(ui)
  await ui.unmount()
  return lines
}

test("a tech lead's board reads the cluster the daemon wrote: the machines, and this repository's agents on the other machines not gone, their tech leads left out", async ($, on) => {
  const lines = await refreshed($, on, { 'cluster/cluster.json': clusterFile(NOW - 10) })
  // This machine's agents from their folders, named with this machine as the cluster names it; the others'
  // from the cluster, each with its stage and since when.
  const agents = lines.filter(line => /^ (tech lead|dev|review|qa|spike)\b/.test(line))
  expect(agents).toEqual([' dev #283 ', ' dev #286 ', ' review #280 ', ' dev #284 ', ' qa #279 ', ' tech lead '])
  const after = (label: string) => {
    const i = lines.indexOf(` ${label} `)
    return `${lines[i]}${lines[i + 1]}`
  }
  expect(after('dev #283')).toBe(' dev #283      in progress  18m  fedora-1a2b')
  expect(after('review #280')).toBe(' review #280   code review   6m  ryzen-7c1e')
  expect(after('qa #279')).toBe(' qa #279       QA           22m  thinkpad-x1  session ended')
  expect(after('tech lead')).toBe(' tech lead                   9m  fedora-1a2b')
  // No agent of the gone machine, nor of another repository.
  expect(lines.some(line => /#281|#9\b/.test(line) && !line.includes('║'))).toBe(false)
  expect(dialog(lines, 'CLUSTER')).toEqual([
    'fedora-1a2b on · here · scheduler',
    '            CPU 41% · RAM 62%',
    '            #283',
    '            checkout free',
    'nuc-9f30    gone 12m',
    '            keeps #281',
    // Its GPU and VRAM after its CPU and RAM, from its presence; its GPU alone for an Intel one, whose presence
    // carries no VRAM; none for a machine whose presence carries none.
    'ryzen-7c1e  on',
    '            CPU 78% · RAM 85% ·',
    '            GPU 64% · VRAM 30%',
    '            #280 #284 #286',
    '            checkout dev #286 ·',
    '            queued: dev #284',
    'thinkpad-x1 paused 5m',
    '            CPU 12% · RAM 40% · GPU 7%',
    '            finishing #279',
    '            checkout qa #279',
    // Last, that it has no workspace trust on this repository, and where the command that gives it is: never the
    // command itself.
    'x1-carbon   on',
    '            CPU 3% · RAM 20%',
    '            no issues here: no',
    '            workspace trust ·',
    '            see team cluster list',
    'zed-0001    gone',
  ])
})

// What a stuck agent of this machine is stuck on comes from its own folder; the detail of an agent in any other
// state is not shown.
test("a stuck agent of this machine: its row ends with what it is stuck on, from its folder; another one's detail is not shown", async ($, on) => {
  const lines = await refreshed($, on, {
    'cluster/cluster.json': clusterFile(NOW - 10),
    'sessions/dev-283/status': JSON.stringify({ role: 'dev', repo: 'acme/widgets', issue: 283, state: 'stuck', stage: 'in progress', since: ago(18), detail: 'silent for 20m with nothing to wait for' }),
  })
  const after = (label: string) => {
    const i = lines.indexOf(` ${label} `)
    return `${lines[i]}${lines[i + 1]}`
  }
  expect(after('dev #283')).toBe(' dev #283      in progress  18m  fedora-1a2b  silent for 20m with nothing to wait for')
  expect(after('tech lead')).toBe(' tech lead                   9m  fedora-1a2b')
})

test('a cluster.json older than a minute: the daemon does not run, so CLUSTER says so, and no agent of another machine is shown', async ($, on) => {
  const lines = await refreshed($, on, { 'cluster/cluster.json': clusterFile(NOW - 4 - 61) })
  expect(lines).toContain('daemon stopped · click to start')
  expect(dialog(lines, 'CLUSTER')).toEqual([])
  expect(lines.filter(line => /^ (tech lead|dev|review|qa)\b/.test(line))).toEqual([' dev #283 ', ' tech lead '])
  // This machine keeps its name, as the daemon last wrote it.
  expect(lines[lines.indexOf(' dev #283 ') + 1]).toBe('   in progress  18m  fedora-1a2b')
})

test('no cluster.json: CLUSTER says the daemon does not run, and the agents have no machine', async ($, on) => {
  const lines = await refreshed($, on, {})
  expect(lines).toContain('daemon stopped · click to start')
  expect(lines[lines.indexOf(' dev #283 ') + 1]).toBe('   in progress  18m')
})

// A tech lead registered from a folder that went away (its main checkout moved or removed): a dispatcher started from
// there never starts, and a restart of the machine does not bring the tech lead back. The user is told, not a log line.
test('a tech lead registered from a folder that is gone: its board says so and how to fix it, and the dispatcher it cannot start is a toast that says why', async ($, on) => {
  const clock = mock.clock(on, { now: 1_800_000_000_000 })
  mock.env(on, { HOME: '/home/u' })
  const state = '/home/u/.local/state/team'
  const files = new Map<string, string>([
    ['sessions/abc-123/role', 'tech-lead'],
    ['sessions/abc-123/cwd', '/home/u/old-name\n'],
    ['sessions/abc-123/status', JSON.stringify({ role: 'tech-lead', repo: 'acme/widgets', state: 'idle', detail: 'waiting for work' })],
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
  on('session.start', () => ({ cwd: '/home/u/old-name' }))
  on('session.cwd', () => ({ value: '/home/u/old-name' }))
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

  await $.session.start({ cwd: '/home/u/old-name', surface: null, isInteractive: false })
  await clock.advance(4000)
  const fix = "Run /team:tech-lead from the repository's main checkout."
  expect(toasts).toContain(
    `The dispatcher cannot start from the folder this tech lead was registered from, which is gone: /home/u/old-name. ${fix}`,
  )
  expect(runs.filter(run => run === 'team daemon start')).toEqual([])
  expect(logs.filter(line => line.startsWith('dispatcher:'))).toEqual([])
  const ui = await $.ui.mount({ ...PANE, props: { ...PANE.props, bodyColumns: 200 }, surface: 'terminal' })
  const said = await ui.find({ type: 'Text', text: /registered from is gone/ })
  expect(said?.text).toBe(`The folder this tech lead was registered from is gone: /home/u/old-name. ${fix}`)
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
  expect(runs.filter(run => run === 'team update start').length).toBe(1)
  await ui.unmount()
})
