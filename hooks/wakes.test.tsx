import type { On } from 'claude-code'
import { expect, mock, test, type Engine } from 'claude-code/testing'

const NOW = 1_800_000_000_000
const START = { cwd: '/repo', surface: null, isInteractive: false } as const

// The session's folder as the `team` commands leave it, by file name; what the module writes lands in it too.
// An inbox, when given, is what a tech lead's repository holds in <data>/team/inbox/<repo>/new.
function folder(on: On, seed: Record<string, string>, inbox: string[] = []): Map<string, string> {
  const files = new Map(Object.entries(seed))
  on('session.id', () => ({ value: 'abc-123' }))
  const name = (path: string) => path.slice(path.lastIndexOf('/') + 1)
  on('fs.read', (_$, e) => {
    const text = files.get(name(e.path))
    if (text === undefined) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: text }
  })
  on('fs.write', (_$, e) => {
    files.set(name(e.path), e.text)
    return { value: undefined }
  })
  // The module writes each file to a temporary file beside it, then moves that onto the file.
  on('fs.rename', (_$, e) => {
    files.set(name(e.to), files.get(name(e.from)) ?? '')
    files.delete(name(e.from))
    return { value: undefined }
  })
  // The checkout the session runs in is there; any other path is one of the folder's files.
  on('fs.exists', (_$, e) => ({ value: e.path === START.cwd || files.has(name(e.path)) }))
  on('fs.list', (_$, e) => ({
    value: e.path.endsWith('/inbox/acme_shop/new') ? inbox.map(n => ({ name: n, kind: 'file' as const, size: 1, mtimeMs: 0, isLink: false })) : [],
  }))
  return files
}

// How a process the module runs ends: its exit status and what it wrote to standard error.
type Ran = { exitCode: number; stderr: string }

// What the engine answers beneath the plugins at the start of a session. The processes the module runs (a
// tech lead starting the daemon, a lookup of a comment on GitHub) are recorded, their command lines
// joined by spaces, and succeed unless `ran` says otherwise for that command line.
function engine(on: On, logs: string[] = [], published = '9.9.9', toasts: string[] = [], ran: (run: string) => Ran | undefined = () => undefined): string[] {
  const runs: string[] = []
  on('session.start', () => ({ cwd: '/repo' }))
  on('ui.log', (_$, e) => {
    logs.push(JSON.stringify(e))
    return { value: undefined }
  })
  on('ui.toast', (_$, e) => {
    toasts.push(e.text)
    return { value: undefined }
  })
  on('command.register', () => ({ value: { command: 'team' } }))
  on('session.model', () => ({ value: 'claude-opus-5-5' }))
  on('session.cwd', () => ({ value: '/repo' }))
  // /color and /rename, which the module runs between turns.
  on('command.run', () => ({ text: '' }))
  // The version published on the plugin's repository: the one running.
  on('http.fetch', () => ({ value: { status: 200, ok: true, headers: {}, text: JSON.stringify({ name: 'team', version: published }) } }))
  on('process.run', (_$, e) => {
    const run = e.argv.join(' ')
    runs.push(run)
    const { exitCode, stderr } = ran(run) ?? { exitCode: 0, stderr: '' }
    return { value: { exitCode, stdout: exitCode === 0 ? 'the dispatcher runs' : '', stderr, isStdoutTruncated: false, isStderrTruncated: false } }
  })
  return runs
}

// GitHub as gh answers a lookup of a comment (`gh api repos/acme/shop/issues/comments/<id> --silent`): 404 for
// the ids deleted, the error given for the ids failing otherwise, nothing for the rest, which exist.
function github(deleted: string[], failing: Record<string, string> = {}): (run: string) => Ran | undefined {
  return run => {
    const id = /^gh api repos\/acme\/shop\/issues\/comments\/(\d+) --silent$/.exec(run)?.[1]
    if (id === undefined) {
      return undefined
    }
    if (deleted.includes(id)) {
      return { exitCode: 1, stderr: 'gh: Not Found (HTTP 404)\n' }
    }
    return failing[id] === undefined ? undefined : { exitCode: 1, stderr: failing[id] }
  }
}

// A comment's link as team dispatch writes it, on an issue or on a pull request of acme/shop.
const link = (id: number, on = 'issues/42') => `https://github.com/acme/shop/${on}#issuecomment-${id}`

function prompts(on: On): string[] {
  const seen: string[] = []
  on('prompt.submit', (_$, e) => {
    seen.push(e.text)
    return { text: e.text }
  })
  return seen
}

test('a team session is woken between turns with what was written to it, once', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  // A developer opens its pane by itself: no surface in a test.
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', state: 'others', detail: 'the tech lead' }),
    wake: `${NOW / 1000}\ttech lead on #42\tUsa la tabella users\thttps://x/42#c101\n`,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)

  await $.session.start(START)
  // Stopped for less than a few seconds: not yet.
  await clock.advance(2000)
  expect(seen).toEqual([])
  await clock.advance(4000)
  expect(logs).toEqual([])
  expect(seen).toEqual(['for you on GitHub: tech lead on #42: Usa la tabella users (https://x/42#c101)'])
  expect(files.get('wake-read')).toBe('1\n')
  await clock.advance(4000)
  expect(seen.length).toBe(1)
})

test('the main checkout freed for a session is delivered only while it is free and the session waits in its queue', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const free = `${NOW / 1000}\tcheckout\tthe main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N\t\n`
  // A QA agent that took the checkout itself before the wake reached it: it holds it.
  const files = folder(on, {
    role: 'qa',
    status: JSON.stringify({ role: 'qa', repo: 'acme/shop', issue: 42, state: 'working', detail: 'testing in the checkout' }),
    checkout: `abc-123\n${NOW / 1000}\n42-feature\n`,
    'checkout.queue': '',
    wake: free,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)

  await $.session.start(START)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('1\n')
  // Another session took it before this one: it waits in the queue again, and the line is dropped.
  files.set('checkout', `other-456\n${NOW / 1000}\n43-other\n`)
  files.set('checkout.queue', 'abc-123\n')
  files.set('wake', `${files.get('wake')}${free}`)
  await clock.advance(6000)
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('2\n')
  // Free, and the session no longer in the queue: dropped too.
  files.delete('checkout')
  files.set('checkout.queue', 'other-456\n')
  files.set('wake', `${files.get('wake')}${free}`)
  await clock.advance(6000)
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('3\n')
  // Free, with the session in the queue: delivered.
  files.set('checkout.queue', 'abc-123\nother-456\n')
  files.set('wake', `${files.get('wake')}${free}`)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual(['for you on GitHub: checkout: the main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N'])
  expect(files.get('wake-read')).toBe('4\n')
})

test('a session outside the team is never woken and runs nothing', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const files = folder(on, { wake: `${NOW / 1000}\ttech lead on #42\tsomething\t\n` })
  const seen = prompts(on)
  engine(on)

  await $.session.start(START)
  await clock.advance(10000)
  expect(seen).toEqual([])
  expect(files.has('wake-read')).toBe(false)
})

test('a tech lead waiting on the user in its chat is left alone; one that asked on GitHub hears the answer', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?' }),
    wake: `${NOW / 1000}\ttester on #44\tchiamalo pippo\t\n`,
  }, ['m1'])
  const seen = prompts(on)
  engine(on)

  await $.session.start(START)
  await clock.advance(10000)
  expect(seen).toEqual([])

  files.set('status', JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?', asked_on: '44' }))
  await clock.advance(2000)
  expect(seen.length).toBe(1)
  expect(seen[0]).toMatch(/^for you on GitHub: tester on #44: chiamalo pippo; 1 message\(s\) from other repositories: team inbox read$/)
})

// The plugin's manifest, which a tech lead's update check reads: the version published is the one running.
const MANIFEST = '{"name":"team","version":"9.9.9","repository":"https://github.com/acme/team"}'

// The engine beneath the turns the module hears, and one turn the wake started: it starts and ends on an
// answer, with no script changing the state in between.
function turns(on: On): void {
  on('turn.start', (_$, e) => ({ turnId: e.turnId }))
  on('turn.complete', () => ({ text: '' }))
}

async function wokenTurn($: Engine): Promise<void> {
  await $.turn.start({ text: '', turnId: 't1' })
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })
}

type Waiting = { state?: string; detail?: string; since?: number; waits_on?: string; asked_on?: number; resume_to?: unknown }

function statusOf(files: Map<string, string>): Waiting {
  return JSON.parse(files.get('status') ?? '{}') as Waiting
}

test('a developer waiting on the tech lead, woken by the tech lead, is answered and stays working after the turn', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', issue: 42, state: 'others', detail: 'waits for tech lead: which table?', waits_on: 'tech lead' }),
    wake: `${NOW / 1000}\ttech lead on #42\tUsa la tabella users\thttps://x/42#c101\n`,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)
  turns(on)

  await $.session.start(START)
  await clock.advance(6000)
  expect(seen.length).toBe(1)
  let status = statusOf(files)
  expect(`${status.state} · ${status.detail}`).toBe('working · answered by tech lead')
  expect(status.waits_on).toBe(undefined)
  expect(status.resume_to).toBe(undefined)

  await wokenTurn($)
  expect(logs).toEqual([])
  status = statusOf(files)
  expect(`${status.state} · ${status.detail}`).toBe('working · answered by tech lead')
})

test('a tech lead comment older than the question a developer waits on, delivered late, leaves the wait; a newer one ends it', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  // The question was asked a minute ago; the first comment was written a minute before it.
  const asked = NOW / 1000 - 60
  const wait = { role: 'dev', issue: 42, state: 'others', detail: 'waits for tech lead: which table?', since: asked, waits_on: 'tech lead' }
  const older = `${asked - 60}\ttech lead on #42\tUsa la tabella users\thttps://x/42#c101\n`
  const files = folder(on, { role: 'dev', status: JSON.stringify(wait), wake: older })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)
  turns(on)

  await $.session.start(START)
  await clock.advance(6000)
  // Delivered all the same: a tech lead line is never dropped for a developer.
  expect(seen).toEqual(['for you on GitHub: tech lead on #42: Usa la tabella users (https://x/42#c101)'])
  let status = statusOf(files)
  expect(`${status.state} · ${status.waits_on}`).toBe('others · tech lead')

  // The turn it wakes, then back to the wait.
  await wokenTurn($)
  status = statusOf(files)
  expect(`${status.state} · ${status.detail} · ${status.waits_on}`).toBe('others · waits for tech lead: which table? · tech lead')

  // While a turn runs, the wait is in resume_to, with its own since.
  files.set('status', JSON.stringify({ ...wait, state: 'working', detail: 'at work', resume_to: { state: 'others', detail: wait.detail, since: asked } }))
  files.set('wake', `${older}${older.replace('c101', 'c102')}`)
  await clock.advance(6000)
  expect(seen.length).toBe(2)
  expect(statusOf(files).waits_on).toBe('tech lead')

  // Written after the question: it ends the wait.
  files.set('status', JSON.stringify(wait))
  files.set('wake', `${older}${older.replace('c101', 'c102')}${asked + 30}\ttech lead on #42\tSì, quella\thttps://x/42#c103\n`)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen.length).toBe(3)
  status = statusOf(files)
  expect(`${status.state} · ${status.detail} · ${status.waits_on}`).toBe('working · answered by tech lead · undefined')
})

// A question a developer asked the tech lead on GitHub ten minutes ago, as team comment records it in its
// `questions`, and the wait it left in its status.
const ASKED = NOW / 1000 - 600
const QUESTION = `${ASKED}\t42\ttech lead\t${link(400)}\twhich table?\n`
const WAIT = { role: 'dev', repo: 'acme/shop', issue: 42, state: 'others', detail: 'waits for tech lead: which table?', since: ASKED, waits_on: 'tech lead' }
const WAITING = `others · waits for tech lead: which table? · ${ASKED} · tech lead`
// GitHub out of reach: the developer's pane reads nothing, and no comment is found deleted.
const noGitHub = (): Ran => ({ exitCode: 1, stderr: '' })
const shown = (files: Map<string, string>) => {
  const { state, detail, since, waits_on } = statusOf(files)
  return `${state} · ${detail} · ${since} · ${waits_on}`
}

test('a developer woken by an --fyi that crossed its question ends its turn waiting, and is not stuck after 20 minutes', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, { role: 'dev', status: JSON.stringify(WAIT), questions: QUESTION, wake: `${ASKED + 18}\ttech lead on #42\tla 43 è chiusa\t${link(401)}\tfyi\n` })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], noGitHub)
  turns(on)

  await $.session.start(START)
  await clock.advance(6000)
  expect(seen).toEqual([`for you on GitHub: tech lead on #42: la 43 è chiusa (${link(401)})`])
  expect(shown(files)).toBe(WAITING)
  await wokenTurn($)
  expect(shown(files)).toBe(WAITING)
  await clock.advance(25 * 60 * 1000)
  expect(shown(files)).toBe(WAITING)

  // The answer, an --fyi too, minutes after the question: the wait is over.
  files.set('wake', `${files.get('wake')}${ASKED + 1500}\ttech lead on #42\tla tabella users\t${link(402)}\tfyi\n`)
  await clock.advance(6000)
  expect(seen.length).toBe(2)
  await wokenTurn($)
  expect(logs).toEqual([])
  expect(`${statusOf(files).state} · ${statusOf(files).detail} · ${statusOf(files).waits_on}`).toBe('working · answered by tech lead · undefined')
})

// What was written to a developer since its question, and whether it answers it: the same rule as team mentions.
for (const { what, line, seen: record, isAnswer } of [
  { what: 'an --fyi less than a minute after the question', line: `${ASKED + 59}\ttech lead on #42\tciao\t${link(401)}\tfyi\n`, seen: '', isAnswer: false },
  { what: 'an --fyi a minute after it', line: `${ASKED + 60}\ttech lead on #42\tciao\t${link(401)}\tfyi\n`, seen: '', isAnswer: true },
  { what: 'an --fyi written once the question was shown', line: `${ASKED + 40}\ttech lead on #42\tciao\t${link(401)}\tfyi\n`, seen: `${ASKED + 10}\t${link(400)}\n`, isAnswer: true },
  { what: 'an --fyi written before it was shown', line: `${ASKED + 18}\ttech lead on #42\tciao\t${link(401)}\tfyi\n`, seen: `${ASKED + 30}\t${link(400)}\n`, isAnswer: false },
  { what: 'a comment that is no --fyi, seconds after it', line: `${ASKED + 18}\ttech lead on #42\tciao\t${link(401)}\n`, seen: '', isAnswer: true },
  { what: 'a note', line: `${ASKED + 300}\ttech lead on #42\tciao\t${link(401)}\tnote\n`, seen: '', isAnswer: false },
  { what: 'a comment on another issue', line: `${ASKED + 300}\ttech lead on #43\tciao\t${link(401, 'issues/43')}\n`, seen: '', isAnswer: false },
]) {
  test(`${what} ${isAnswer ? 'answers' : 'does not answer'} the question of the developer it wakes`, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    mock.env(on, { HOME: '/home/u' })
    on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
    const files = folder(on, { role: 'dev', status: JSON.stringify(WAIT), questions: QUESTION, wake: line, seen: record })
    const seen = prompts(on)
    const logs: string[] = []
    engine(on, logs, '9.9.9', [], noGitHub)
    turns(on)

    await $.session.start(START)
    await clock.advance(6000)
    expect(seen.length).toBe(1)
    await wokenTurn($)
    expect(logs).toEqual([])
    expect(shown(files)).toBe(isAnswer ? `working · answered by tech lead · ${NOW / 1000 + 6} · undefined` : WAITING)
  })
}

test('a developer whose question is open ends its turn waiting, whatever set its state since it asked; done stays done', async ($, on) => {
  mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  // Two questions: the wait is for the last one open.
  const second = `${ASKED + 60}\t42\tqa #42\t${link(403)}\tagain?\n`
  const files = folder(on, { role: 'dev', status: JSON.stringify(WAIT), questions: QUESTION + second, wake: `${ASKED + 300}\tqa #42 on #42\tpassato\t${link(404)}\tfyi\n`, 'wake-read': '1\n' })
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], noGitHub)
  turns(on)
  const turn = async (status: object) => {
    await $.turn.start({ text: '', turnId: 't1' })
    files.set('status', JSON.stringify(status))
    await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })
    return shown(files)
  }

  await $.session.start(START)
  // As team status working, or a prompt of the user's, leaves it: no wait to put back.
  expect(await turn({ role: 'dev', repo: 'acme/shop', issue: 42, state: 'working', detail: 'waits for CI', since: NOW / 1000, busy_until: NOW / 1000 + 2400 })).toBe(WAITING)
  // As team review request leaves it: it waits already, on someone else.
  expect(await turn({ role: 'dev', repo: 'acme/shop', issue: 42, state: 'others', detail: 'waits for the code review on #42', since: NOW / 1000 })).toBe(`others · waits for the code review on #42 · ${NOW / 1000} · undefined`)
  expect(await turn({ role: 'dev', repo: 'acme/shop', issue: 42, state: 'done', detail: 'pushed', since: NOW / 1000 })).toBe(`done · pushed · ${NOW / 1000} · undefined`)
  expect(logs).toEqual([])
})

test('a developer waiting on the tech lead, woken by someone else, is back to waiting after the turn', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', issue: 42, state: 'others', detail: 'waits for tech lead: which table?', waits_on: 'tech lead' }),
    wake: `${NOW / 1000}\tqa #42 on #42\tLa pagina non carica\thttps://x/50#c102\n`,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)
  turns(on)

  await $.session.start(START)
  await clock.advance(6000)
  expect(seen.length).toBe(1)
  expect(statusOf(files).state).toBe('others')

  await wokenTurn($)
  expect(logs).toEqual([])
  const status = statusOf(files)
  expect(`${status.state} · ${status.detail}`).toBe('others · waits for tech lead: which table?')
  expect(status.waits_on).toBe('tech lead')
})

test('a tech lead that asked the user on GitHub, woken by the user\'s answer, no longer waits on the user', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?', asked_on: 44, waits_on: 'the user' }),
    wake: `${NOW / 1000}\tthe user on #44\tchiamalo pippo\thttps://x/44#c201\n`,
  })
  const seen = prompts(on)
  engine(on)
  turns(on)

  await $.session.start(START)
  await clock.advance(6000)
  expect(seen.length).toBe(1)
  let status = statusOf(files)
  expect(`${status.state} · ${status.detail}`).toBe('working · answered by the user')
  expect(status.waits_on).toBe(undefined)

  await wokenTurn($)
  status = statusOf(files)
  expect(status.state).not.toBe('you')
  expect(status.resume_to).toBe(undefined)
})

test('a tech lead waiting on the user in its chat is woken by the user\'s GitHub comment, with every fresh line, and no longer waits', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?' }),
    wake: `${at}\tdev #42 on #42\tQuale tabella?\thttps://x/42#c301\n${at + 30}\tthe user on #44\tchiamalo pippo\thttps://x/44#c302\n`,
    'plugin.json': MANIFEST,
  }, ['m1'])
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)
  turns(on)

  await $.session.start(START)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen.length).toBe(1)
  expect(seen[0]).toMatch(
    /^for you on GitHub: dev #42 on #42: Quale tabella\? \(https:\/\/x\/42#c301\); the user on #44: chiamalo pippo \(https:\/\/x\/44#c302\); 1 message\(s\) from other repositories: team inbox read$/,
  )
  expect(files.get('wake-read')).toBe('2\n')
  let status = statusOf(files)
  expect(`${status.state} · ${status.detail}`).toBe('working · answered by the user')
  expect(status.resume_to).toBe(undefined)

  await wokenTurn($)
  status = statusOf(files)
  expect(status.state).toBe('idle')
})

test('a wake for a comment the session already answered on GitHub starts no turn', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    wake: `${at}\tthe user on #44\tchiamalo pippo\thttps://x/44#c302\n`,
    // A note on the thread after the comment: the user's comment is answered.
    commented: `${at + 60}\t44\t\n`,
    'plugin.json': MANIFEST,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)

  await $.session.start(START)
  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('1\n')
})

test('an agent\'s comment is answered only by a later comment to that agent; the user\'s only on its thread', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    wake: [
      `${at}\tdev #42 on #42\tQuale tabella?\thttps://x/42#c301`,
      `${at}\tqa #42 on #42\tLa pagina non carica\thttps://x/50#c302`,
      `${at}\tthe user on #45\taltro tema\thttps://x/45#c303`,
      `${at}\tcheckout\tthe main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N\t`,
      '',
    ].join('\n'),
    // The main checkout is free, and the session waits in its queue.
    'checkout.queue': 'abc-123\n',
    // Both agents' comments had reached the tech lead (team mentions listed them) before its comments below.
    seen: `${at + 5}\thttps://x/42#c301\n${at + 5}\thttps://x/50#c302\n`,
    commented: [
      // Before the comments: nothing is answered by it.
      `${at - 30}\t42\tdev #42`,
      // A note on the thread, and a comment to someone else: not an answer to the developer.
      `${at + 30}\t42\t`,
      `${at + 40}\t42\tqa #42`,
      // The user's comment on #45 is not answered on #44.
      `${at + 50}\t44\t`,
      '',
    ].join('\n'),
    'plugin.json': MANIFEST,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)

  await $.session.start(START)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual([
    'for you on GitHub: dev #42 on #42: Quale tabella? (https://x/42#c301); the user on #45: altro tema (https://x/45#c303); checkout: the main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N',
  ])
  expect(files.get('wake-read')).toBe('4\n')
})

test('a question to the tech lead it wrote to the asker about before the question reached it is still delivered, and then seen', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    wake: `${at}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`,
    // Written to the developer mid-turn, after the question was asked but before any wake or list showed it.
    commented: `${at + 30}\t42\tdev #42\n`,
    seen: `${at - 600}\t${link(200)}\n`,
    'plugin.json': MANIFEST,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], github([]))

  await $.session.start(START)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual([`for you on GitHub: dev #42 on #42: Quale tabella? (${link(301)})`])
  // Delivered: it has reached the tech lead now, after what was there already.
  const [before, added, ...rest] = (files.get('seen') ?? '').split('\n')
  expect(before).toBe(`${at - 600}\t${link(200)}`)
  const [time, delivered] = (added ?? '').split('\t')
  expect(delivered).toBe(link(301))
  expect(Number(time)).toBeGreaterThanOrEqual(NOW / 1000)
  expect(rest).toEqual([''])
})

test('a question to the tech lead team mentions listed, then written to, is not delivered', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    wake: `${at}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`,
    // Listed by team mentions, listed again later: the first time it reached the tech lead counts.
    seen: `${at + 10}\t${link(301)}\n${at + 60}\t${link(301)}\n`,
    commented: `${at + 30}\t42\tdev #42\n`,
    'plugin.json': MANIFEST,
  })
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github([]))

  await $.session.start(START)
  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('1\n')
  expect(lookups(runs)).toEqual([])
  expect(files.get('seen')).toBe(`${at + 10}\t${link(301)}\n${at + 60}\t${link(301)}\n`)
})

test('a tech lead waiting in its chat is left alone for the user\'s comment it already answered', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?' }),
    wake: `${at}\tthe user on #44\tchiamalo pippo\thttps://x/44#c302\n`,
    commented: `${at + 60}\t44\tdev #44\n`,
  })
  const seen = prompts(on)
  engine(on)

  await $.session.start(START)
  await clock.advance(10000)
  expect(seen).toEqual([])
  expect(statusOf(files).state).toBe('you')
})

// The lookups of comments on GitHub among the processes the module ran, in order.
const lookups = (runs: string[]) => runs.filter(run => run.startsWith('gh api repos/acme/shop/issues/comments/'))

test('a queued wake whose comment was deleted is not delivered', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', issue: 42, state: 'others', detail: 'waits for tech lead: which table?', waits_on: 'tech lead' }),
    wake: `${at}\ttech lead on #42\tUsa la tabella users\t${link(101)}\n`,
  })
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github(['101']))

  await $.session.start(START)
  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('1\n')
  expect(lookups(runs)).toEqual(['gh api repos/acme/shop/issues/comments/101 --silent'])
  // Nothing reached it: it still waits.
  expect(statusOf(files).waits_on).toBe('tech lead')
})

test('a queued wake a developer already answered on its thread is not delivered, and GitHub is not asked', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', issue: 42, state: 'working', detail: 'at work' }),
    wake: [
      `${at}\treview #42 on #42\tFAIL: manca il test\t${link(101)}`,
      `${at + 40}\tqa #42 on #42\tLa pagina non carica\t${link(102, 'pull/50')}`,
      '',
    ].join('\n'),
    commented: [
      // A note on the thread answers the reviewer's comment before it.
      `${at + 30}\t42\t`,
      // A comment to the tech lead answers the QA agent's too: a developer's answer is anything it wrote after.
      `${at + 50}\t42\ttech lead`,
      '',
    ].join('\n'),
  })
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github([]))

  await $.session.start(START)
  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('2\n')
  expect(lookups(runs)).toEqual([])
})

test('a tech lead line is delivered to a developer that commented after it', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', issue: 42, state: 'working', detail: 'at work' }),
    wake: `${at}\ttech lead on #42\tUsa la tabella users\t${link(101)}\n`,
    // A note and a comment to the tech lead after it: neither drops the tech lead's line.
    commented: `${at + 30}\t42\t\n${at + 50}\t42\ttech lead\n`,
  })
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github([]))

  await $.session.start(START)
  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([`for you on GitHub: tech lead on #42: Usa la tabella users (${link(101)})`])
  expect(files.get('wake-read')).toBe('1\n')
  // Only a deleted comment is dropped: GitHub is asked about it.
  expect(lookups(runs)).toEqual(['gh api repos/acme/shop/issues/comments/101 --silent'])
})

test('a queued wake with another comment left is delivered with that one only', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', issue: 42, state: 'working', detail: 'at work' }),
    wake: [
      `${at + 20}\ttech lead on #42\tcopia cancellata\t${link(101)}`,
      `${at}\tqa #42 on #42\tgià risposto\t${link(102)}`,
      `${at + 20}\ttech lead on #42\tUsa la tabella users\t${link(103)}`,
      // GitHub failing otherwise tells nothing: the comment stays.
      `${at + 20}\tqa #42 on #42\tLa pagina non carica\t${link(104, 'pull/50')}`,
      `${at + 30}\tcheckout\tthe main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N\t`,
      '',
    ].join('\n'),
    commented: `${at + 10}\t42\t\n`,
  })
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github(['101'], { '104': 'gh: Bad Gateway (HTTP 502)\n' }))

  await $.session.start(START)
  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([
    `for you on GitHub: tech lead on #42: Usa la tabella users (${link(103)}); qa #42 on #42: La pagina non carica (${link(104, 'pull/50')}); checkout: the main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N`,
  ])
  expect(files.get('wake-read')).toBe('5\n')
  // The answered comment is never looked up; each other comment once.
  expect([...lookups(runs)].sort()).toEqual([101, 103, 104].map(id => `gh api repos/acme/shop/issues/comments/${id} --silent`))
})

test('a tech lead waiting in its chat is left alone for the user\'s deleted comment, asked about once', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?' }),
    wake: [`${at}\tdev #42 on #42\tQuale tabella?\t${link(201)}`, `${at + 30}\tthe user on #44\tchiamalo pippo\t${link(202, 'issues/44')}`, ''].join('\n'),
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  })
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github(['202']))

  await $.session.start(START)
  await clock.advance(20000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(statusOf(files).state).toBe('you')
  expect(files.has('wake-read')).toBe(false)
  expect([...lookups(runs)].sort()).toEqual([201, 202].map(id => `gh api repos/acme/shop/issues/comments/${id} --silent`))
})

// A request of the main loop to the model, in the turn given, answered beneath the plugins.
function requests(on: On): void {
  on('turn.step', async function* (_$, e) {
    return { turnId: e.turnId, index: e.index, answer: '', toolUses: [], stopReason: 'end_turn', usage: null }
  })
}

async function request($: Engine, turnId = 't1', index = 0): Promise<void> {
  for await (const _ of $.turn.step({ turnId, index, model: 'claude-opus-5-5', messageCount: 1 })) {
    // The response's pieces: none here.
  }
}

// The text of each note a plugin appended to the conversation, in order.
const notes = (session: { appended: () => readonly { door: string; message: { content: readonly { type: string; [field: string]: unknown }[] } }[] }) =>
  session.appended().filter(row => row.door === 'note').map(row => row.message.content.map(block => String(block.text ?? '')).join(''))

// The links of the repository's `seen`, in order.
const seenLinks = (files: Map<string, string>) => (files.get('seen') ?? '').split('\n').filter(line => line !== '').map(line => line.split('\t')[1])

type Submit = Parameters<Engine['prompt']['submit']>[0]

test('a question to a tech lead holding for the user goes into its conversation once, is seen once a request carries it, and wakes nobody', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?' }),
    wake: [`${at}\tdev #42 on #42\tQuale tabella?\t${link(301)}`, `${at + 10}\tcheckout\tthe main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N\t`, ''].join('\n'),
    'checkout.queue': 'abc-123\n',
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  }, ['m1'])
  const session = mock.session(on)
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], github([]))
  turns(on)
  requests(on)

  await $.session.start(START)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(notes(session)).toEqual([`for you on GitHub: dev #42 on #42: Quale tabella? (${link(301)})`])
  // No turn: the rest waits for the user, the checkout and the inbox included.
  expect(seen).toEqual([])
  expect(files.has('wake-read')).toBe(false)
  // The append resolved, and no request carried it yet: not seen.
  expect(files.has('seen')).toBe(false)
  await clock.advance(20000)
  expect(notes(session).length).toBe(1)

  // The user writes in the chat: the first request of that turn carries the note.
  await $.prompt.submit({ text: 'chiamalo pippo', origin: { kind: 'composer' } } as Submit)
  await $.turn.start({ text: 'chiamalo pippo', turnId: 't1' })
  expect(files.has('seen')).toBe(false)
  await request($)
  await clock.settle()
  expect(seenLinks(files)).toEqual([link(301)])
  await request($, 't1', 1)
  await clock.settle()
  expect(seenLinks(files)).toEqual([link(301)])
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  // At rest after the turn: the question is not delivered again, what waited is.
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen.length).toBe(2)
  expect(seen[1]).toMatch(/^for you on GitHub: checkout: the main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N; 1 message\(s\) from other repositories: team inbox read$/)
  expect(files.get('wake-read')).toBe('2\n')
  expect(files.get('carried')).toBe('')
  expect(notes(session).length).toBe(1)
})

test('a question whose note is refused waits for the end of the hold, as before notes, asked about once', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?' }),
    wake: `${at}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`,
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  })
  const refusals: string[] = []
  on('session.append', (_$, e) => {
    refusals.push(e.door)
    return { deny: 'no notes here' }
  })
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github([]))

  await $.session.start(START)
  await clock.advance(20000)
  expect(refusals).toEqual(['note'])
  expect(logs.length).toBe(1)
  expect(logs[0]).toContain('no notes here')
  expect(seen).toEqual([])
  expect(lookups(runs)).toEqual(['gh api repos/acme/shop/issues/comments/301 --silent'])

  files.set('status', JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }))
  await clock.advance(2000)
  expect(seen).toEqual([`for you on GitHub: dev #42 on #42: Quale tabella? (${link(301)})`])
  expect(refusals.length).toBe(1)
})

test('a question to a tech lead at rest wakes it as before, with no note', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    wake: `${at}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`,
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  })
  const session = mock.session(on)
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], github([]))

  await $.session.start(START)
  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual([`for you on GitHub: dev #42 on #42: Quale tabella? (${link(301)})`])
  expect(notes(session)).toEqual([])
  expect(seenLinks(files)).toEqual([link(301)])
})

test('a question to a tech lead busy in a turn goes into its conversation, and the turn\'s end wakes nobody for it', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  })
  const session = mock.session(on)
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github([]))
  turns(on)
  requests(on)

  await $.session.start(START)
  await $.turn.start({ text: 'parliamo della 44', turnId: 't1' })
  await request($)
  // The dispatcher writes the question while the turn runs.
  files.set('wake', `${NOW / 1000}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`)
  await clock.advance(2000)
  expect(notes(session)).toEqual([`for you on GitHub: dev #42 on #42: Quale tabella? (${link(301)})`])
  expect(lookups(runs)).toEqual([`gh api repos/acme/shop/issues/comments/301 --silent`])
  await clock.advance(4000)
  expect(notes(session).length).toBe(1)
  expect(files.has('seen')).toBe(false)
  // The turn's next request carries it.
  await request($, 't1', 1)
  await clock.settle()
  expect(seenLinks(files)).toEqual([link(301)])
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('1\n')
  expect(statusOf(files).state).toBe('idle')
})

test('a question appended in a turn that ends with no request after it wakes the tech lead as before', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  })
  const session = mock.session(on)
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], github([]))
  turns(on)
  requests(on)

  await $.session.start(START)
  await $.turn.start({ text: 'parliamo della 44', turnId: 't1' })
  await request($)
  // It arrives while the turn's last answer is written.
  files.set('wake', `${NOW / 1000}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`)
  await clock.advance(2000)
  expect(notes(session).length).toBe(1)
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual([`for you on GitHub: dev #42 on #42: Quale tabella? (${link(301)})`])
  expect(seenLinks(files)).toEqual([link(301)])
  expect(files.get('carried')).toBe('')
  // The turn it woke carries the note too: seen once.
  await $.turn.start({ text: '', turnId: 't2' })
  await request($, 't2')
  await clock.settle()
  expect(seenLinks(files)).toEqual([link(301)])
})

for (const [from, isAnswer] of [['dev #42', true], ['qa #42', false]] as const) {
  test(`a tech lead waiting on dev #42, busy in a turn, ${isAnswer ? 'stops waiting once dev #42\'s answer is carried' : 'still waits after a note from someone else'}`, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    mock.env(on, { HOME: '/home/u' })
    on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
    const files = folder(on, {
      role: 'tech-lead',
      status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'others', detail: 'waits for dev #42: quale tabella?', waits_on: 'dev #42' }),
      'dispatcher.alive': String(NOW / 1000),
      'plugin.json': MANIFEST,
    })
    const session = mock.session(on)
    const logs: string[] = []
    engine(on, logs, '9.9.9', [], github([]))
    turns(on)
    requests(on)

    await $.session.start(START)
    await $.turn.start({ text: 'parliamo della 44', turnId: 't1' })
    files.set('wake', `${NOW / 1000}\t${from} on #42\tla tabella users\t${link(301)}\n`)
    await clock.advance(2000)
    expect(notes(session).length).toBe(1)
    await request($)
    await clock.settle()
    let status = statusOf(files)
    expect(`${status.state} · ${status.detail}`).toBe(isAnswer ? 'working · answered by dev #42' : 'working · at work')
    expect(status.waits_on).toBe(isAnswer ? undefined : 'dev #42')
    await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })
    expect(logs).toEqual([])
    status = statusOf(files)
    expect(status.resume_to).toBe(undefined)
    expect(`${status.state} · ${status.waits_on}`).toBe(isAnswer ? 'idle · undefined' : 'others · dev #42')
  })
}

test('a note still waiting for its request when the process ended is read back as not carried, and a wake delivers its comment', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  // The process that appended the note ended before a request of its loop carried it: the note went with it.
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    wake: `${at}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`,
    carried: `0\tdev #42 on #42\t${link(301)}\n`,
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  })
  const session = mock.session(on)
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], github([]))
  turns(on)
  requests(on)

  // A new process: the turn its resume starts makes the first request.
  await $.session.start(START)
  expect(files.get('carried')).toBe('')
  await $.turn.start({ text: 'go on', turnId: 't1' })
  await request($)
  await clock.settle()
  expect(files.has('seen')).toBe(false)
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual([`for you on GitHub: dev #42 on #42: Quale tabella? (${link(301)})`])
  expect(seenLinks(files)).toEqual([link(301)])
  expect(files.get('wake-read')).toBe('1\n')
  expect(notes(session)).toEqual([])
})

test('a note still waiting for its request when the plugin reloads in place is carried by the next request, and no wake delivers it', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const at = NOW / 1000 - 120
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'you', detail: 'Come lo chiamiamo?' }),
    'dispatcher.alive': String(NOW / 1000),
    'plugin.json': MANIFEST,
  })
  const session = mock.session(on)
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], github([]))
  turns(on)
  requests(on)

  await $.session.start(START)
  // The module before the reload appended the note, which waits in this process for its request.
  files.set('wake', `${at}\tdev #42 on #42\tQuale tabella?\t${link(301)}\n`)
  files.set('carried', `0\tdev #42 on #42\t${link(301)}\n`)
  // The reload: the new module starts in the same process and reads the note back as waiting.
  await $.session.start(START)
  expect(files.get('carried')).toBe(`0\tdev #42 on #42\t${link(301)}\n`)
  await clock.advance(6000)
  // Holding for the user: no wake, no second note.
  expect(seen).toEqual([])
  expect(notes(session)).toEqual([])

  // The user writes in the chat: the first request of that turn carries the note.
  await $.prompt.submit({ text: 'chiamalo pippo', origin: { kind: 'composer' } } as Submit)
  await $.turn.start({ text: 'chiamalo pippo', turnId: 't1' })
  await request($)
  await clock.settle()
  expect(seenLinks(files)).toEqual([link(301)])
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  await clock.advance(6000)
  expect(logs).toEqual([])
  expect(seen).toEqual(['chiamalo pippo'])
  expect(files.get('wake-read')).toBe('1\n')
  expect(files.get('carried')).toBe('')
})

// The agents other than a tech lead, by role, with the issue they work on.
for (const role of ['dev', 'review', 'qa', 'spike'] as const) {
  test(`a comment to a ${role} busy in a turn, the user's too, goes into its conversation, and the turn's end wakes nobody for it`, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    mock.env(on, { HOME: '/home/u' })
    on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
    const files = folder(on, {
      role,
      status: JSON.stringify({ role, repo: 'acme/shop', issue: 42, state: 'working', detail: 'at work' }),
      // A developer's pane read GitHub a moment ago: not again in this test.
      github: JSON.stringify({ at: NOW / 1000 }),
    })
    const session = mock.session(on)
    const seen = prompts(on)
    const logs: string[] = []
    const runs = engine(on, logs, '9.9.9', [], github([]))
    turns(on)
    requests(on)

    await $.session.start(START)
    await $.turn.start({ text: 'go on', turnId: 't1' })
    await request($)
    // The tech lead and the user write to it while the turn runs.
    files.set('wake', [`${NOW / 1000}\ttech lead on #42\tFermati\t${link(301)}`, `${NOW / 1000 + 1}\tthe user on #42\tAspetta il rilascio\t${link(302)}`, ''].join('\n'))
    await clock.advance(2000)
    expect(notes(session)).toEqual([`for you on GitHub: tech lead on #42: Fermati (${link(301)}); the user on #42: Aspetta il rilascio (${link(302)})`])
    expect([...lookups(runs)].sort()).toEqual([301, 302].map(id => `gh api repos/acme/shop/issues/comments/${id} --silent`))
    await clock.advance(4000)
    expect(notes(session).length).toBe(1)
    // The turn's next request carries it.
    await request($, 't1', 1)
    await clock.settle()
    await $.turn.complete({ answer: 'fermo', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

    await clock.advance(10000)
    expect(logs).toEqual([])
    expect(seen).toEqual([])
    expect(files.get('wake-read')).toBe('2\n')
    expect(files.get('carried')).toBe('')
    // The repository's `seen` is its tech lead's alone.
    expect(files.has('seen')).toBe(false)
    expect(notes(session).length).toBe(1)
  })
}

// The engine beneath the prompts the module submits: a prompt enters, and its turn starts, only once its hooks have
// run (the settings' UserPromptSubmit ones among them, which can take seconds), so each submit resolves only at
// `enter`.
function entering(on: On): { seen: string[]; enter: () => void } {
  const seen: string[] = []
  const held: (() => void)[] = []
  on('prompt.submit', async (_$, e) => {
    seen.push(e.text)
    await new Promise<void>(resolve => held.push(resolve))
    return { text: e.text }
  })
  return { seen, enter: () => held.splice(0).forEach(resolve => resolve()) }
}

// The two comments of the sightings, 3 seconds apart: the tech lead's `## Technical decisions` note, then its --fyi
// to the developer about them. The second lands in `wake` before the wake reads it, while the wake's prompt enters
// (submitted, its turn not started yet), or in the turn the wake started.
for (const lands of ['before the wake', "while the wake's prompt enters", 'in the woken turn'] as const) {
  test(`two comments to a developer 3 seconds apart, the second landing ${lands}, reach it together and never in a wake after the turn`, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    mock.env(on, { HOME: '/home/u' })
    on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
    const decisions = `${NOW / 1000}\ttech lead on #42\t## Technical decisions\t${link(301)}\n`
    const fyi = `${NOW / 1000 + 3}\ttech lead on #42\tLe decisioni sono nel commento sopra\t${link(302)}\n`
    const files = folder(on, {
      role: 'dev',
      status: JSON.stringify({ role: 'dev', repo: 'acme/shop', issue: 42, state: 'others', detail: 'waits for tech lead: quale tabella?', waits_on: 'tech lead' }),
      // Its pane read GitHub a moment ago: not again in this test.
      github: JSON.stringify({ at: NOW / 1000 }),
      wake: lands === 'before the wake' ? decisions + fyi : decisions,
    })
    const session = mock.session(on)
    const { seen, enter } = entering(on)
    const logs: string[] = []
    engine(on, logs, '9.9.9', [], github([]))
    turns(on)
    requests(on)
    const both = `for you on GitHub: tech lead on #42: ## Technical decisions (${link(301)}); tech lead on #42: Le decisioni sono nel commento sopra (${link(302)})`
    const first = `for you on GitHub: tech lead on #42: ## Technical decisions (${link(301)})`
    const second = `for you on GitHub: tech lead on #42: Le decisioni sono nel commento sopra (${link(302)})`

    await $.session.start(START)
    await clock.advance(6000)
    expect(seen).toEqual([lands === 'before the wake' ? both : first])
    if (lands === "while the wake's prompt enters") {
      // Its prompt is still entering: the session is about to be busy, and the second goes into its conversation.
      files.set('wake', decisions + fyi)
      await clock.advance(4000)
      expect(seen.length).toBe(1)
      expect(notes(session)).toEqual([second])
    }
    await $.turn.start({ text: seen[0] ?? '', turnId: 't1' })
    enter()
    // The woken turn's first request carries what waits for it.
    await request($)
    await clock.settle()
    if (lands === 'in the woken turn') {
      files.set('wake', decisions + fyi)
      await clock.advance(2000)
      expect(notes(session)).toEqual([second])
      await request($, 't1', 1)
      await clock.settle()
    }
    await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

    await clock.advance(10000)
    expect(logs).toEqual([])
    expect(seen.length).toBe(1)
    expect(notes(session)).toEqual(lands === 'before the wake' ? [] : [second])
    expect(files.get('wake-read')).toBe('2\n')
    expect(files.get('carried') ?? '').toBe('')
  })
}

test('a wake whose prompt is dropped leaves the session at rest: the next wake delivers what came while it entered', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const decisions = `${NOW / 1000}\ttech lead on #42\t## Technical decisions\t${link(301)}\n`
  const fyi = `${NOW / 1000 + 3}\ttech lead on #42\tLe decisioni sono nel commento sopra\t${link(302)}\n`
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ role: 'dev', repo: 'acme/shop', issue: 42, state: 'others', detail: 'waits for tech lead: quale tabella?' }),
    github: JSON.stringify({ at: NOW / 1000 }),
    wake: decisions,
  })
  const session = mock.session(on)
  // The first prompt is dropped once its hooks have run (a settings hook blocked it); the next ones enter.
  const seen: string[] = []
  let drop: (() => void) | undefined
  on('prompt.submit', async (_$, e) => {
    seen.push(e.text)
    if (seen.length > 1) {
      return { text: e.text }
    }
    await new Promise<void>(resolve => {
      drop = resolve
    })
    return { drop: 'blocked by a hook' }
  })
  const logs: string[] = []
  engine(on, logs, '9.9.9', [], github([]))

  await $.session.start(START)
  await clock.advance(6000)
  expect(seen).toEqual([`for you on GitHub: tech lead on #42: ## Technical decisions (${link(301)})`])
  files.set('wake', decisions + fyi)
  await clock.advance(4000)
  expect(notes(session)).toEqual([`for you on GitHub: tech lead on #42: Le decisioni sono nel commento sopra (${link(302)})`])
  drop?.()
  await clock.advance(4000)
  expect(logs).toEqual([])
  expect(seen).toEqual([
    `for you on GitHub: tech lead on #42: ## Technical decisions (${link(301)})`,
    `for you on GitHub: tech lead on #42: Le decisioni sono nel commento sopra (${link(302)})`,
  ])
  expect(files.get('wake-read')).toBe('2\n')
})

for (const [from, isAnswer] of [['tech lead', true], ['qa #42', false]] as const) {
  test(`a developer that asked the tech lead in a turn works until the turn ends, then ${isAnswer ? "no longer waits, the tech lead's answer carried in the turn" : 'waits, after a note from someone else'}`, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    mock.env(on, { HOME: '/home/u' })
    on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
    const files = folder(on, { role: 'dev', status: JSON.stringify({ role: 'dev', issue: 42, state: 'working', detail: 'at work' }) })
    const session = mock.session(on)
    const seen = prompts(on)
    const logs: string[] = []
    engine(on, logs, '9.9.9', [], github([]))
    turns(on)
    requests(on)

    await $.session.start(START)
    await $.turn.start({ text: 'go on', turnId: 't1' })
    await request($)
    // Another command sets a state half a minute in (team checkout-scheduler checkout-release); then team comment
    // asks the tech lead, a minute in, and keeps the wait for the turn's end. The comment comes after the question.
    const released = NOW / 1000 + 30
    const asked = NOW / 1000 + 60
    const question = { state: 'others', detail: 'waits for tech lead: which table?', since: asked }
    const working = { role: 'dev', issue: 42, state: 'working', detail: 'gave the checkout back', since: released }
    files.set('status', JSON.stringify({ ...working, resume_to: question, waits_on: 'tech lead' }))
    files.set('wake', `${asked + 30}\t${from} on #42\tla tabella users\t${link(301)}\n`)
    await clock.advance(2000)
    expect(notes(session).length).toBe(1)
    await request($, 't1', 1)
    await clock.settle()
    let status = statusOf(files)
    expect(`${status.state} · ${status.detail} · ${status.waits_on}`).toBe(isAnswer ? 'working · answered by tech lead · undefined' : 'working · gave the checkout back · tech lead')
    await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

    await clock.advance(10000)
    expect(logs).toEqual([])
    expect(seen).toEqual([])
    status = statusOf(files)
    expect(status.resume_to).toBe(undefined)
    // Answered: since the answer was carried. Still waiting: since the question.
    expect(`${status.state} · ${status.detail} · ${status.since} · ${status.waits_on}`).toBe(
      isAnswer ? `working · answered by tech lead · ${NOW / 1000 + 2} · undefined` : `others · waits for tech lead: which table? · ${asked} · tech lead`,
    )
  })
}

test('a tech lead that asked the user on GitHub in a turn works until the turn ends, then waits on the user', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'working', detail: 'at work' }),
    'plugin.json': MANIFEST,
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)
  turns(on)

  await $.session.start(START)
  await $.turn.start({ text: 'go on', turnId: 't1' })
  // team comment asks the user on #42 a minute in, and keeps the wait for the turn's end.
  const asked = NOW / 1000 + 60
  const question = { state: 'you', detail: 'Rilascio la 0.9.1?', since: asked }
  files.set('status', JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'working', detail: 'at work', since: NOW / 1000, resume_to: question, asked_on: 42, waits_on: 'the user' }))
  await clock.advance(4000)
  expect(statusOf(files).state).toBe('working')
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  const status = statusOf(files)
  expect(`${status.state} · ${status.detail} · ${status.since} · ${status.waits_on} · ${status.asked_on}`).toBe(`you · Rilascio la 0.9.1? · ${asked} · the user · 42`)
  expect(status.resume_to).toBe(undefined)
})

test('the user writing to a team session ends its wait; the plugin\'s own prompts do not', async ($, on) => {
  mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const waiting = JSON.stringify({ role: 'dev', state: 'you', detail: 'which port?', resume_to: { state: 'you', detail: 'x', since: 1 } })
  const files = folder(on, { role: 'dev', status: waiting })
  const origins: string[] = []
  const logs: string[] = []
  on('ui.log', (_$, e) => {
    logs.push(JSON.stringify(e))
    return { value: undefined }
  })
  on('prompt.submit', (_$, e) => {
    origins.push(e.origin.kind)
    return { text: e.text }
  })

  type Submit = Parameters<typeof $.prompt.submit>[0]
  // A wake the plugin submitted: not the user, the wait stays.
  await $.prompt.submit({ text: 'for you on GitHub: tech lead on #43: 4000', origin: { kind: 'plugin', name: 'team' } } as Submit)
  expect(JSON.parse(files.get('status') ?? '{}').state).toBe('you')
  // As the engine stamps a prompt typed at the session's prompt.
  await $.prompt.submit({ text: 'usa la 4000', origin: { kind: 'composer' } } as Submit)
  expect(origins).toEqual(['plugin', 'composer'])
  expect(logs).toEqual([])
  const status = JSON.parse(files.get('status') ?? '{}') as { state?: string; detail?: string; resume_to?: unknown }
  expect(`${status.state} ${status.detail}`).toBe('working with you')
  expect(status.resume_to).toBe(undefined)
})

test('a tech lead the user comes back to after a pause hears that its inbox holds messages', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  folder(on, { role: 'tech-lead', status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }) }, ['m1', 'm2'])
  const contexts: string[][] = []
  on('prompt.submit', (_$, e) => {
    contexts.push([...(e.context ?? [])])
    return { text: e.text }
  })
  type Submit = Parameters<typeof $.prompt.submit>[0]

  await $.prompt.submit({ text: 'come siamo messi?', origin: { kind: 'composer' } } as Submit)
  await clock.advance(60000)
  await $.prompt.submit({ text: 'e poi?', origin: { kind: 'composer' } } as Submit)
  expect(contexts[0]?.join(' ')).toMatch(/^📨 2 message\(s\) from other repositories wait in your inbox/)
  // A minute later it is the same conversation: no note again.
  expect(contexts[1]).toEqual([])
})

// A tech lead whose repository had its last cycle in the daemon an hour ago: the daemon is stopped.
function stoppedDispatcher(on: On, extra: Record<string, string> = {}): void {
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  folder(on, {
    role: 'tech-lead',
    status: JSON.stringify({ role: 'tech-lead', repo: 'acme/shop', state: 'idle', detail: 'waiting for work' }),
    'dispatcher.alive': String(NOW / 1000 - 3600),
    cwd: '/repo',
    'plugin.json': '{"name":"team","version":"9.9.9","repository":"https://github.com/acme/team"}',
    ...extra,
  })
}

test('a tech lead starts the stopped daemon, and does not try again at once', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  stoppedDispatcher(on)
  const logs: string[] = []
  const runs = engine(on, logs)

  await $.session.start(START)
  await clock.advance(4000)
  expect(logs).toEqual([])
  expect(runs.filter(run => run === 'team daemon start').length).toBe(1)
  await clock.advance(20000)
  expect(runs.length).toBe(1)
})

test('a daemon the user stopped by hand stays stopped', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  stoppedDispatcher(on, { stopped: String(NOW / 1000 - 60) })
  const runs = engine(on)

  await $.session.start(START)
  await clock.advance(8000)
  expect(runs).toEqual([])
})

test('a tech lead finds a newer version of the plugin and says so, once', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  stoppedDispatcher(on, { 'dispatcher.alive': String(NOW / 1000) })
  const toasts: string[] = []
  const runs = engine(on, [], '9.10.0', toasts)

  await $.session.start(START)
  await clock.advance(4000)
  expect(toasts).toEqual(['team 9.10.0 is out: click update at the foot of the board'])
  expect(runs).toEqual([])
  await clock.advance(20000)
  expect(toasts.length).toBe(1)
})

test("the effort of the session's requests to the model is kept for the summary", async ($, on) => {
  mock.clock(on, { now: NOW })
  on('turn.step', async function* (_$, e) {
    return { turnId: e.turnId, index: e.index, answer: '', toolUses: [], stopReason: 'end_turn', usage: null }
  })
  const written: string[] = []
  on('state.set', (_$, e, next) => {
    if (e.key === 'effort') {
      written.push(String(e.value))
    }
    return next(e)
  })

  for await (const _ of $.turn.step({ turnId: 't1', index: 0, model: 'claude-opus-5-5', effort: 'xhigh', messageCount: 1 })) {
    // The response's pieces: none here.
  }
  expect(written).toEqual(['xhigh'])
})

// The tests of the usage limit cross minutes of the module's 2-second ticks on the fake clock: no real-time wait,
// the CPU of the ticks, slower on a busy machine, past the kit's default 5000 ms there. Each that crosses more than
// a minute gets 30 s.
const LIMIT_WAKE = 'The usage limit has reset: go on where you stopped.'

type Window = { window: string; outcome: string; used: number | null; resets_at: string | null }

// The plan usage the dispatcher keeps for the board (clessidra --json) for a config folder, /home/u/.claude
// unless given, with these windows, each reset written as clessidra writes a time.
function plan(windows: Window[], config = '/home/u/.claude'): Record<string, string> {
  return {
    [`${config.replace(/\//g, '_')}.json`]: JSON.stringify({
      account: config,
      windows: windows.map(w => ({ ...w, runs_out_at: null, short_by_minutes: null })),
    }),
  }
}

// Times around NOW (2027-01-15T08:00:00Z).
const IN_A_MINUTE = '2027-01-15T09:01:00.873694+01:00'
const IN_FIVE_MINUTES = '2027-01-15T09:05:00.000000+01:00'
const A_MINUTE_AGO = '2027-01-15T08:59:00.873694+01:00'
const IN_FOUR_HOURS = '2027-01-15T13:00:00.000000+01:00'
const NEXT_WEEK = '2027-01-20T09:00:00.000000+01:00'

// The 5-hour window at its limit, resetting at `reset`, the weekly one far from it.
function usage(reset: string): Record<string, string> {
  return plan([
    { window: '5h', outcome: 'limit_reached', used: 100, resets_at: reset },
    { window: '7d', outcome: 'lasts', used: 40, resets_at: NEXT_WEEK },
  ])
}

// A turn that ends on an API error (the usage limit or another), of the main loop or of a subagent, as the
// module hears it: its start and its end. No StopFailure: on an account whose organization seats Claude Code's
// built-in sec-default, that plugin runs first on it and does not pass it on.
async function failingTurn($: Engine, agentId?: string): Promise<void> {
  const agent = agentId === undefined ? {} : { agentId }
  await $.turn.start({ text: '', turnId: 't0', ...agent })
  await $.turn.complete({ answer: '', durationMs: 1000, isAborted: false, turnId: 't0', reason: 'error', ...agent })
}

// A session of that role, idle at its last turn's end, the plan usage given beside its folder.
function limited(on: On, role: string, plan: Record<string, string>): { seen: string[]; logs: string[]; files: Map<string, string> } {
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, { role, status: JSON.stringify({ role, issue: 42, state: 'working', detail: 'at work' }), ...plan })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)
  turns(on)
  return { seen, logs, files }
}

for (const [role, who] of [['dev', 'developer'], ['tech-lead', 'tech lead'], ['qa', 'QA agent']] as const) {
  test(`a ${who} whose turn ended on the usage limit, with no StopFailure, is woken once the limit has reset: never before, never twice`, { timeoutMs: 30000 }, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    const { seen, logs } = limited(on, role, usage(IN_A_MINUTE))

    await $.session.start(START)
    await failingTurn($)
    await clock.advance(58000)
    expect(seen).toEqual([])
    await clock.advance(4000)
    expect(seen).toEqual([LIMIT_WAKE])
    await clock.advance(10000)
    expect(seen.length).toBe(1)
    // The turn the wake started, and what follows it: no wake again for the same stop.
    await wokenTurn($)
    await clock.advance(60000)
    expect(seen.length).toBe(1)
    expect(logs).toEqual([])
  })
}

test('a session woken before the limit resets that goes on is not woken at the reset', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen } = limited(on, 'dev', usage(IN_A_MINUTE))

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(10000)
  await wokenTurn($)
  await clock.advance(120000)
  expect(seen).toEqual([])
})

test('a session stopped on the usage limit again after its wake is woken again at the next reset', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen, files } = limited(on, 'dev', usage(IN_A_MINUTE))

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(62000)
  expect(seen).toEqual([LIMIT_WAKE])
  // The woken turn stops on the limit again: the file still says the reset that passed, so nothing yet.
  await failingTurn($)
  await clock.advance(60000)
  expect(seen.length).toBe(1)
  // The dispatcher reads the plan usage again: the window's next reset, five minutes after NOW.
  files.set('_home_u_.claude.json', usage(IN_FIVE_MINUTES)['_home_u_.claude.json'] ?? '')
  await clock.advance(120000)
  expect(seen.length).toBe(1)
  await clock.advance(60000)
  expect(seen).toEqual([LIMIT_WAKE, LIMIT_WAKE])
})

// Two sessions of one account stop on the 5-hour limit a few minutes apart. The dispatcher reads the plan usage
// every 5 minutes: the read before the stops still shows the window running out, the next one at its limit.
// Each session runs its own module, so each is a test of its own, on the same times. The clock crosses about 211 of
// the module's ticks, which a loaded machine runs slower: hence the longer time.
for (const [who, after] of [['first', 0], ['second', 150000]] as const) {
  test(`the ${who} of two sessions stopped on the 5-hour limit minutes apart is woken once after the reset`, { timeoutMs: 40000 }, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    const { seen, files } = limited(on, 'dev', plan([
      { window: '5h', outcome: 'runs_out', used: 99, resets_at: IN_FIVE_MINUTES },
      { window: '7d', outcome: 'runs_out', used: 98, resets_at: NEXT_WEEK },
    ]))

    await $.session.start(START)
    await clock.advance(after)
    await failingTurn($)
    await clock.advance(180000 - after)
    files.set('_home_u_.claude.json', usage(IN_FIVE_MINUTES)['_home_u_.claude.json'] ?? '')
    await clock.advance(118000)
    expect(seen).toEqual([])
    await clock.advance(4000)
    expect(seen).toEqual([LIMIT_WAKE])
    await wokenTurn($)
    await clock.advance(120000)
    expect(seen.length).toBe(1)
  })
}

// A session of another account's config folder stops on the 5-hour limit; a minute later the user signs in to
// another account on that folder (/login in another of its sessions, which goes on working), and the
// dispatcher's next read of the plan usage shows that account: no window at its limit, its 5-hour window
// resetting hours later. The limit the session stopped on still resets when it did.
test('a session stopped on the 5-hour limit is woken once it has reset, though the plan usage read after the stop shows another account signed in on its config folder', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const config = '/home/u/.claude-work'
  mock.env(on, { HOME: '/home/u', CLAUDE_CONFIG_DIR: config })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const before = plan([
    { window: '5h', outcome: 'runs_out', used: 99, resets_at: IN_FIVE_MINUTES },
    { window: '7d', outcome: 'lasts', used: 40, resets_at: NEXT_WEEK },
  ], config)
  const files = folder(on, { role: 'dev', status: JSON.stringify({ role: 'dev', issue: 42, state: 'working', detail: 'at work' }), ...before })
  const seen = prompts(on)
  engine(on)
  turns(on)

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(120000)
  // The reset found for the stop, kept beside it.
  expect(files.get('limited')).toBe(`${NOW / 1000}\t${NOW / 1000 + 300}\n`)
  for (const [name, text] of Object.entries(plan([
    { window: '5h', outcome: 'lasts', used: 15, resets_at: IN_FOUR_HOURS },
    { window: '7d', outcome: 'lasts', used: 12, resets_at: NEXT_WEEK },
  ], config))) {
    files.set(name, text)
  }
  await clock.advance(182000)
  expect(seen).toEqual([LIMIT_WAKE])
})

test("no wake for a subagent's turn that ended on the usage limit", { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen } = limited(on, 'dev', usage(IN_A_MINUTE))

  await $.session.start(START)
  await failingTurn($, 'a1')
  await clock.advance(120000)
  expect(seen).toEqual([])
})

test('no wake from a plan usage read before the window started', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen } = limited(on, 'dev', usage(A_MINUTE_AGO))

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(120000)
  expect(seen).toEqual([])
})

test("with no window at its limit, a session stopped on the usage limit is woken at the 5-hour window's reset, not the weekly one's", { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen } = limited(on, 'dev', plan([
    { window: '5h', outcome: 'runs_out', used: 95, resets_at: IN_A_MINUTE },
    { window: '7d', outcome: 'runs_out', used: 97, resets_at: NEXT_WEEK },
  ]))

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(58000)
  expect(seen).toEqual([])
  await clock.advance(4000)
  expect(seen).toEqual([LIMIT_WAKE])
  await clock.advance(60000)
  expect(seen.length).toBe(1)
})

test('with no window at its limit, no wake when the 5-hour window reset before the stop, even if the weekly one resets soon', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen } = limited(on, 'dev', plan([
    { window: '5h', outcome: 'runs_out', used: 97, resets_at: A_MINUTE_AGO },
    { window: '7d', outcome: 'lasts', used: 40, resets_at: IN_A_MINUTE },
  ]))

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(120000)
  expect(seen).toEqual([])
})

test('no wake right after the stop with no plan usage to read, and nothing logged', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen, logs } = limited(on, 'dev', {})

  await $.session.start(START)
  await failingTurn($)
  await clock.advance(120000)
  expect(seen).toEqual([])
  expect(logs).toEqual([])
})

// The plan usage of an account whose 5-hour window has not started, so has no reset, the weekly one too early
// to say.
const NOT_STARTED = plan([
  { window: '5h', outcome: 'no_data', used: null, resets_at: null },
  { window: '7d', outcome: 'too_early', used: 2, resets_at: NEXT_WEEK },
])

// A session stopped on the usage limit a minute short of 5 hours ago, no reset found for the stop yet.
const ALMOST_FIVE_HOURS_AGO = NOW / 1000 - 5 * 3600 + 60

for (const [what, usage] of [['a plan usage that knows no reset for the stop', NOT_STARTED], ['no plan usage to read', {}]] as const) {
  test(`with ${what}, a session stopped on the usage limit is woken 5 hours after the stop, once`, { timeoutMs: 30000 }, async ($, on) => {
    const clock = mock.clock(on, { now: NOW })
    const { seen, files } = limited(on, 'dev', { limited: `${ALMOST_FIVE_HOURS_AGO}\n`, ...usage })

    await $.session.start(START)
    await clock.advance(58000)
    expect(seen).toEqual([])
    await clock.advance(4000)
    expect(seen).toEqual([LIMIT_WAKE])
    expect(files.get('limited')).toBe('')
    await clock.advance(60000)
    expect(seen.length).toBe(1)
  })
}

test('a session stopped on the weekly limit is woken at the reset found for the stop, not 5 hours after it', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  const { seen, files } = limited(on, 'dev', {
    limited: `${ALMOST_FIVE_HOURS_AGO}\n`,
    ...plan([
      { window: '5h', outcome: 'lasts', used: 10, resets_at: IN_FOUR_HOURS },
      { window: '7d', outcome: 'limit_reached', used: 100, resets_at: NEXT_WEEK },
    ]),
  })

  await $.session.start(START)
  await clock.advance(120000)
  expect(seen).toEqual([])
  expect(files.get('limited')).toBe(`${ALMOST_FIVE_HOURS_AGO}\t${Date.parse('2027-01-20T08:00:00Z') / 1000}\n`)
})

// Done is final: what the module sets after team done leaves a done session done, so the dispatcher removes it.
const DONE = { role: 'dev', issue: 42, state: 'done', detail: 'pushed 1a2b3c4 to main, its run green', since: NOW / 1000 - 30 }

test('a done session is never woken: the lines that wait for it are dropped, and it stays done', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  // Two comments written to it during the turn that ran team done, one already read by an earlier wake;
  // team comment, run after team done, still recorded whom it wrote to; and a stop on the usage limit, reset since.
  const files = folder(on, {
    role: 'dev',
    status: JSON.stringify({ ...DONE, waits_on: 'tech lead' }),
    wake: [
      `${NOW / 1000 - 600}\ttech lead on #42\tGià letto\thttps://x/42#c100`,
      `${NOW / 1000 - 300}\ttech lead on #42\tUsa la tabella users\thttps://x/42#c101`,
      `${NOW / 1000 - 60}\ttech lead on #42\tNever mind\thttps://x/42#c102`,
      '',
    ].join('\n'),
    'wake-read': '1\n',
    limited: `${NOW / 1000 - 3600}\n`,
    ...usage(A_MINUTE_AGO),
  })
  const seen = prompts(on)
  const logs: string[] = []
  engine(on, logs)
  turns(on)

  await $.session.start(START)
  // Its lines and the limit's reset are all due: a session that is not done is woken once quiet for 5 seconds.
  await clock.advance(10000)
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('3\n')
  expect(logs).toEqual([])
  const status = JSON.parse(files.get('status') ?? '{}') as typeof DONE
  expect(`${status.state} · ${status.detail} · ${status.since}`).toBe(`done · pushed 1a2b3c4 to main, its run green · ${DONE.since}`)
})

// Silent since 21 minutes ago, past the 20 a session that is not done turns stuck after, and two minutes of the
// module's 2-second ticks, past the wait for a failed turn's error: seconds of real time, more on a busy machine,
// past the kit's default 5000 ms there. It gets the time that work takes.
test('a done session stays done when a turn of its fails, the user writes to it or it is silent', { timeoutMs: 30000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, { role: 'dev', status: JSON.stringify(DONE) })
  prompts(on)
  engine(on)
  turns(on)
  const state = () => {
    const status = JSON.parse(files.get('status') ?? '{}') as typeof DONE
    return `${status.state} · ${status.detail} · ${status.since}`
  }

  await $.session.start(START)
  await failingTurn($)
  expect(state()).toBe(`done · pushed 1a2b3c4 to main, its run green · ${DONE.since}`)
  type Submit = Parameters<typeof $.prompt.submit>[0]
  await $.prompt.submit({ text: 'ancora una cosa', origin: { kind: 'composer' } } as Submit)
  expect(state()).toBe(`done · pushed 1a2b3c4 to main, its run green · ${DONE.since}`)
  files.set('idle', `${NOW / 1000 - 21 * 60}\n`)
  await clock.advance(124000)
  expect(state()).toBe(`done · pushed 1a2b3c4 to main, its run green · ${DONE.since}`)
})

test('a done session busy in a turn gets no note: what is written to it is dropped, as between turns', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, { role: 'dev', status: JSON.stringify(DONE) })
  const session = mock.session(on)
  const seen = prompts(on)
  const logs: string[] = []
  const runs = engine(on, logs, '9.9.9', [], github([]))
  turns(on)
  requests(on)

  await $.session.start(START)
  // The turn that ran team done is still writing its last answer.
  await $.turn.start({ text: 'go on', turnId: 't1' })
  await request($)
  files.set('wake', `${NOW / 1000}\ttech lead on #42\tGrazie\t${link(301)}\n`)
  await clock.advance(6000)
  expect(notes(session)).toEqual([])
  expect(lookups(runs)).toEqual([])
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  await clock.advance(10000)
  expect(logs).toEqual([])
  expect(seen).toEqual([])
  expect(files.get('wake-read')).toBe('1\n')
  expect(statusOf(files).state).toBe('done')
})

test('a done session stays done at the end of a turn whose comment kept a wait for it', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  on('ui.open', () => ({ value: { isPlaced: false, reason: 'no surface in a test' } }))
  const files = folder(on, { role: 'dev', status: JSON.stringify(DONE) })
  const logs: string[] = []
  engine(on, logs)
  turns(on)

  await $.session.start(START)
  await $.turn.start({ text: 'go on', turnId: 't1' })
  // The turn that ran team done asks the tech lead something after it: team comment keeps the wait for the turn's end.
  files.set('status', JSON.stringify({ ...DONE, resume_to: { state: 'others', detail: 'waits for tech lead: ok?', since: NOW / 1000 }, waits_on: 'tech lead' }))
  await $.turn.complete({ answer: 'fatto', durationMs: 1000, isAborted: false, turnId: 't1', reason: 'answer' })

  await clock.advance(4000)
  expect(logs).toEqual([])
  const status = statusOf(files)
  expect(`${status.state} · ${status.detail} · ${status.since}`).toBe(`done · ${DONE.detail} · ${DONE.since}`)
  expect(status.resume_to).toBe(undefined)
})
