import type { On } from 'claude-code'
import { expect, mock, test } from 'claude-code/testing'

const NOW = 1_800_000_000_000
const START = { cwd: '/repo', surface: null, isInteractive: false } as const
const STATE = '/home/u/.local/state/team'
const WORKTREE = '/repo/.claude/worktrees/42-checkout-page'

const PANE = {
  plugin: 'team',
  component: 'Pane',
  requestId: 'team-dev',
  props: {
    title: 'Team',
    isFocused: false,
    bodyColumns: 72,
    placement: 'dock',
    scroll: { offset: 0, bodyRows: 40 },
    view: {},
  },
} as const

// The commit team push pushed to the default branch, and its runs as the module last read them.
const PUSHED = 'f00dfeed1234567890'
const RUNS = { sha: PUSHED, total: 3, failed: 0, pending: 0 }

// The pull request of an issue with the label pr, as the module keeps it.
const PR = {
  number: 50,
  title: 'Checkout page with saved cards',
  url: 'https://github.com/acme/shop/pull/50',
  state: 'OPEN',
  checks: { total: 3, failed: 0, pending: 0 },
}

// This developer's status, as the `team` commands write it.
const STATUS = {
  role: 'dev',
  repo: 'acme/shop',
  issue: 42,
  title: 'Checkout page with saved cards, and the old one removed for good',
  branch: '42-checkout-page',
  state: 'others',
  detail: 'waits for QA on #42',
  since: NOW / 1000 - 540,
}

// The team's state as the `team` commands leave it, by path under its folder: this developer's session (abc-123),
// another one holding the checkout, and the repository's records. What the module writes lands in it too.
function seeded(on: On, extra: Record<string, string> = {}): Map<string, string> {
  const files = new Map<string, string>(
    Object.entries({
      'sessions/abc-123/role': 'dev',
      'sessions/abc-123/cwd': WORKTREE,
      'sessions/abc-123/status': JSON.stringify(STATUS),
      'sessions/other-1/status': JSON.stringify({ role: 'dev', repo: 'acme/shop', issue: 7, state: 'working' }),
      'repos/acme_shop/base': 'main',
      // The repository's remote, as the team commands wrote it: the module goes by that name, whatever it is.
      'repos/acme_shop/remote': 'fork',
      'repos/acme_shop/ci': 'green',
      'repos/acme_shop/checkout': `other-1\n${NOW / 1000 - 600}\n7-search\n`,
      'repos/acme_shop/checkout.queue': 'qa-9\nabc-123\n',
      ...extra,
    }),
  )
  on('session.id', () => ({ value: 'abc-123' }))
  on('fs.read', (_$, e) => {
    if (e.path.endsWith('/.claude-plugin/plugin.json')) {
      return { value: '{"name":"team","version":"9.9.9"}' }
    }
    const text = files.get(e.path.slice(STATE.length + 1))
    if (!e.path.startsWith(`${STATE}/`) || text === undefined) {
      throw new Error(`ENOENT: ${e.path}`)
    }
    return { value: text }
  })
  on('fs.write', (_$, e) => {
    files.set(e.path.slice(STATE.length + 1), e.text)
    return { value: undefined }
  })
  // The module writes each file to a temporary file beside it, then moves that onto the file.
  on('fs.rename', (_$, e) => {
    files.set(e.to.slice(STATE.length + 1), files.get(e.from.slice(STATE.length + 1)) ?? '')
    files.delete(e.from.slice(STATE.length + 1))
    return { value: undefined }
  })
  on('fs.list', () => ({ value: [] }))
  return files
}

// The engine beneath the plugin: the worktree's git answers (the branch's head on the remote: `head`, none when
// ''), GitHub's (`gh`, recorded with where it ran, answered by `github`), the panes opened, the logs.
function engine(on: On, github: (argv: readonly string[]) => string = () => '', logs: string[] = [], head = 'abc123def') {
  const asked: string[] = []
  const opened: string[] = []
  on('session.start', () => ({ cwd: '/repo' }))
  on('session.cwd', () => ({ value: '/repo' }))
  on('session.model', () => ({ value: 'claude-opus-5-5' }))
  on('command.register', () => ({ value: { command: 'team' } }))
  on('command.run', () => ({ text: '' }))
  on('ui.log', (_$, e) => {
    logs.push(JSON.stringify(e))
    return { value: undefined }
  })
  on('ui.open', (_$, e) => {
    opened.push(e.id)
    return { value: { isPlaced: false, reason: 'no surface in a test' } }
  })
  on('process.run', (_$, e) => {
    const line = e.argv.join(' ')
    const answer = (stdout: string) => ({ value: { exitCode: 0, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } })
    if (e.argv[0] === 'gh') {
      asked.push(`${e.init?.cwd ?? ''}: ${line}`)
      return answer(github(e.argv))
    }
    if (e.init?.cwd !== WORKTREE) {
      return { value: { exitCode: 128, stdout: '', stderr: 'not a git repository', isStdoutTruncated: false, isStderrTruncated: false } }
    }
    if (line === 'git rev-list --count fork/main..HEAD') {
      return answer('3\n')
    }
    if (line === 'git diff --shortstat fork/main...HEAD') {
      return answer(' 4 files changed, 120 insertions(+), 15 deletions(-)\n')
    }
    if (line === 'git rev-parse HEAD') {
      return answer('abc123def\n')
    }
    if (line === 'git rev-parse --verify -q refs/remotes/fork/42-checkout-page') {
      return head === '' ? { value: { exitCode: 1, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } } : answer(`${head}\n`)
    }
    return answer('')
  })
  return { asked, opened }
}

test("a developer's pane shows its issue, status, branch and pushed head, push and its runs, work and state, and its summary", async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  // GitHub read a minute ago: not asked again.
  seeded(on, {
    'sessions/abc-123/status': JSON.stringify({ ...STATUS, pushed: PUSHED }),
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000 - 60, status: 'In review', qa: true, runs: RUNS }),
    'repos/acme_shop/review/42': 'abc123def\t2026-11-27T09:00:00Z\tthe code holds',
    'repos/acme_shop/qa/42': 'requested\tabc123def\t42\tabc-123\t42-checkout-page',
  })
  const logs: string[] = []
  const { asked, opened } = engine(on, () => '', logs)

  await $.session.start(START)
  await clock.advance(2000)
  expect(logs).toEqual([])
  expect(asked).toEqual([])
  // It opens by itself once the session runs, as the board does.
  expect(opened).toEqual(['team-dev'])

  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  // The title: a dialog titled DEV #42, the repository's name centered in its thin inner frame.
  expect((await ui.find({ type: 'Text', text: /DEV #42/ }))?.text).toMatch(/^  ╔═+ DEV #42 ═+╗$/)
  expect((await ui.find({ type: 'Text', text: /│ +shop +│/ }))?.text).toMatch(/^  ║ │ +shop +│ ║▓$/)
  // ISSUE: a link labelled with its number and title, the title cut to the pane's width (72 less the 2 sides
  // and the label column).
  const [issue, push] = await ui.findAll({ type: 'Link' })
  expect(issue?.props.href).toBe('https://github.com/acme/shop/issues/42')
  const issueLabel = String(issue?.children[0] ?? '')
  expect([...issueLabel].length).toBe(62)
  expect(issueLabel).toMatch(/^#42 Checkout page with saved cards, and the old one removed.*…$/)
  expect((await ui.find({ type: 'Text', text: /^STATUS / }))?.text).toBe('STATUS  In review')
  // BRANCH: its name and its head on the remote, as git in the worktree has it.
  expect((await ui.find({ type: 'Text', text: /^BRANCH / }))?.text).toBe('BRANCH  42-checkout-page · pushed abc123d')
  // PUSH: a link to the commit pushed to the default branch, then its runs.
  expect(push?.props.href).toBe(`https://github.com/acme/shop/commit/${PUSHED}`)
  expect(push?.children).toEqual(['f00dfee'])
  expect((await ui.find({ type: 'Text', text: /^PUSH / }))?.text).toMatch(/^PUSH {4}\S*f00dfee on main$/)
  expect((await ui.find({ type: 'Text', text: /^ +runs green$/ }))?.text).toBe('        runs green')
  expect((await ui.find({ type: 'Text', text: /^runs green$/ }))?.props.color).toBe('green')
  // WORK: from git in the worktree.
  expect((await ui.find({ type: 'Text', text: /^WORK / }))?.text).toBe('WORK    3 commits · 4 files · +120 -15')
  // STATE: the board's verb and age, on the color of the state, then what it waits on.
  const state = await ui.find({ type: 'Text', text: /^ waiting 9m $/ })
  expect(state?.props.backgroundColor).toBe('#827dbd')
  expect((await ui.find({ type: 'Text', text: /waits for QA/ }))?.text).toBe('        waits for QA on #42')
  // The summary.
  expect((await ui.find({ type: 'Text', text: /SUMMARY/ }))?.text).toMatch(/^  ╔═+ SUMMARY ═+╗$/)
  expect((await ui.find({ type: 'Text', text: /║ checkout/ }))?.text).toMatch(/║ checkout +held by dev #7 · you are 2 of 2 in the queue +║▓$/)
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +code review passed · QA asked +║▓$/)
  expect((await ui.find({ type: 'Text', text: /║ main CI/ }))?.text).toMatch(/║ main CI +green +║▓$/)
  expect((await ui.find({ type: 'Text', text: /║ model/ }))?.text).toMatch(/║ model +Opus 5\.5 +║▓$/)
  expect((await ui.find({ type: 'Text', text: /team 9\.9\.9/ }))?.text.trim()).toBe('team 9.9.9')
  await ui.unmount()
})

test("the work is unknown until a script has found the repository's remote", async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const files = seeded(on, { 'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000 - 60, status: 'In review', qa: true, runs: null }) })
  files.delete('repos/acme_shop/remote')
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /^WORK / }))?.text).toBe('WORK    ?')
  await ui.unmount()
})

// Five minutes of the module's 2-second ticks, in a developer session that reads its pane every other tick: seconds
// of real time, past 15 on a busy machine. It gets the time that work takes.
test('GitHub is read at most every 5 minutes, and the runs of a push made since show', { timeoutMs: 60000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const files = seeded(on)
  let listed = '[]'
  // The branch was never pushed.
  const { asked } = engine(on, argv => (argv[1] === 'api' ? '{"status":"In progress","review":false,"qa":false,"pr":false}' : listed), [], '')

  await $.session.start(START)
  await clock.advance(2000)
  // One issue query, from the worktree; no runs to read before a push.
  expect(asked.length).toBe(1)
  expect(asked[0]).toMatch(new RegExp(`^${WORKTREE}: gh api graphql .*status \\{ name \\} labels.* -F o=acme -F n=shop -F i=42 `))
  // The issue query reads the labels review, qa and pr; no pull request to list for an issue without pr.
  expect(asked[0]).toContain('review: ([.labels.nodes[].name] | index("review") != null)')
  expect(asked[0]).toContain('pr: ([.labels.nodes[].name] | index("pr") != null)')
  expect(JSON.parse(files.get('sessions/abc-123/github') ?? '{}')).toEqual({ at: NOW / 1000 + 2, status: 'In progress', review: false, qa: false, byPr: false, pr: null, runs: null })
  await clock.advance(4000)

  let ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /^STATUS / }))?.text).toBe('STATUS  In progress')
  expect((await ui.find({ type: 'Text', text: /^BRANCH / }))?.text).toBe('BRANCH  42-checkout-page · not pushed')
  expect((await ui.find({ type: 'Text', text: /^PUSH / }))?.text).toBe('PUSH    none yet')
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +no code review · no QA +║▓$/)
  expect((await ui.find({ type: 'Text', text: /║ checkout/ }))?.text).toMatch(/║ checkout +held by dev #7 · you are 2 of 2 in the queue +║▓$/)
  await ui.unmount()

  // The developer pushes (team push): the push shows at once, its runs once GitHub is read again, 5 minutes on.
  files.set('sessions/abc-123/status', JSON.stringify({ ...STATUS, pushed: PUSHED }))
  listed = JSON.stringify([
    { status: 'completed', conclusion: 'failure' },
    { status: 'in_progress', conclusion: '' },
    { status: 'completed', conclusion: 'success' },
  ])
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /^PUSH / }))?.text).toMatch(/^PUSH {4}\S*f00dfee on main$/)
  expect((await ui.find({ type: 'Text', text: /^runs \.\.\.$/ }))?.text).toBe('runs ...')
  await ui.unmount()
  await clock.advance(60000)
  expect(asked.length).toBe(1)
  // Past 5 minutes since the first read, 2 seconds after the start.
  await clock.advance(4 * 60000)
  // The issue query, then the runs of the commit pushed.
  expect(asked.length).toBe(3)
  expect(asked[2]).toBe(`${WORKTREE}: gh run list --repo acme/shop --commit ${PUSHED} --limit 50 --json status,conclusion`)
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  const runs = await ui.find({ type: 'Text', text: /^runs failed/ })
  expect(runs?.text).toBe('runs failed: 1 of 3')
  expect(runs?.props.color).toBe('red')
  await ui.unmount()
})

test('the runs of another commit than the one pushed do not show', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  seeded(on, {
    'sessions/abc-123/status': JSON.stringify({ ...STATUS, pushed: PUSHED }),
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000, status: 'In review', qa: false, runs: { ...RUNS, sha: 'older0000', pending: 1 } }),
  })
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /^runs / }))?.text).toBe('runs ...')
  await ui.unmount()
})

// The same five minutes as above, for an issue with the label pr.
test("an issue with the label pr shows its branch's pull request with its state and checks, and no push", { timeoutMs: 60000 }, async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const files = seeded(on)
  let listed = '[]'
  const { asked } = engine(on, argv => (argv[1] === 'api' ? '{"status":"In review","review":true,"qa":false,"pr":true}' : listed))

  await $.session.start(START)
  await clock.advance(2000)
  // One issue query, then the branch's newest pull request, in any state, from the worktree.
  expect(asked.length).toBe(2)
  expect(asked[1]).toBe(`${WORKTREE}: gh pr list --repo acme/shop --head 42-checkout-page --state all --limit 1 --json number,title,url,state,statusCheckRollup`)
  expect(JSON.parse(files.get('sessions/abc-123/github') ?? '{}')).toEqual({ at: NOW / 1000 + 2, status: 'In review', review: true, qa: false, byPr: true, pr: null, runs: null })
  await clock.advance(4000)
  let ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /^PR / }))?.text).toBe('PR      none yet')
  expect(await ui.find({ type: 'Text', text: /^PUSH / })).toBeFalsy()
  await ui.unmount()

  // The developer opens it: it shows once GitHub is read again, 5 minutes on.
  listed = JSON.stringify([
    {
      number: 50,
      title: 'Checkout page',
      url: 'https://github.com/acme/shop/pull/50',
      state: 'OPEN',
      statusCheckRollup: [
        { __typename: 'CheckRun', status: 'COMPLETED', conclusion: 'FAILURE' },
        { __typename: 'CheckRun', status: 'IN_PROGRESS', conclusion: '' },
        { __typename: 'StatusContext', state: 'SUCCESS' },
      ],
    },
  ])
  await clock.advance(60000)
  expect(asked.length).toBe(2)
  // Past 5 minutes since the first read, 2 seconds after the start.
  await clock.advance(4 * 60000)
  expect(asked.length).toBe(4)
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Link', text: /\/pull\/50/ }))?.children).toEqual(['#50 Checkout page'])
  const checks = await ui.find({ type: 'Text', text: /^checks failed/ })
  expect(checks?.text).toBe('checks failed: 1 of 3')
  expect(checks?.props.color).toBe('red')
  await ui.unmount()
})

test("a pull request's checks: green, going, none; its state as GitHub has it", async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const read = (pr: object) => JSON.stringify({ at: NOW / 1000, status: 'In review', review: false, qa: false, byPr: true, pr, runs: null })
  const files = seeded(on, { 'sessions/abc-123/github': read(PR) })
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  let ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Link', text: /\/pull\/50/ }))?.children).toEqual(['#50 Checkout page with saved cards'])
  expect((await ui.find({ type: 'Text', text: /open · checks green/ }))?.text).toBe('        open · checks green')
  expect((await ui.find({ type: 'Text', text: /^checks green$/ }))?.props.color).toBe('green')
  await ui.unmount()

  files.set('sessions/abc-123/github', read({ ...PR, checks: { total: 3, failed: 0, pending: 2 } }))
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /checks running/ }))?.text).toContain('checks running: 2 of 3')
  await ui.unmount()

  files.set('sessions/abc-123/github', read({ ...PR, state: 'MERGED', checks: { total: 0, failed: 0, pending: 0 } }))
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /merged · no checks/ }))?.text).toBe('        merged · no checks')
  await ui.unmount()
})

test('a checkout taken as it is shows as-is after its holder', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const files = seeded(on, {
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000, status: 'In progress', qa: false, runs: null }),
    'repos/acme_shop/checkout': `other-1\n${NOW / 1000 - 600}\nmain\nas-is\n`,
  })
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  let ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ checkout/ }))?.text).toMatch(/║ checkout +held by dev #7 as-is · you are 2 of 2 in the queue +║▓$/)
  await ui.unmount()

  // This session holds it as it is.
  files.set('repos/acme_shop/checkout', `abc-123\n${NOW / 1000}\nmain\nas-is\n`)
  files.set('repos/acme_shop/checkout.queue', '')
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ checkout/ }))?.text).toMatch(/║ checkout +held by you as-is +║▓$/)
  await ui.unmount()
})

test('you are N of M in the queue gives the order checkout.queue has, as the scheduler wrote it', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  // Five waiting, this session third: team checkout-scheduler writes them in the order it would choose them now.
  const files = seeded(on, {
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000, status: 'In progress', qa: false, runs: null }),
    'repos/acme_shop/checkout.queue': 'qa-70\ndev-30\nabc-123\ndev-60\nqa-2\n',
  })
  engine(on)
  // row: the summary's checkout row, as the pane draws it now.
  const row = async () => {
    const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
    const text = (await ui.find({ type: 'Text', text: /║ checkout/ }))?.text
    await ui.unmount()
    return text
  }

  await $.session.start(START)
  await clock.advance(2000)
  expect(await row()).toMatch(/║ checkout +held by dev #7 · you are 3 of 5 in the queue +║▓$/)

  // The scheduler's next run, its ratio grown while it waited: first.
  files.set('repos/acme_shop/checkout.queue', 'abc-123\nqa-70\ndev-30\ndev-60\nqa-2\n')
  await clock.advance(4000)
  expect(await row()).toMatch(/║ checkout +held by dev #7 · you are 1 of 5 in the queue +║▓$/)

  // Passed by the others: last.
  files.set('repos/acme_shop/checkout.queue', 'qa-70\ndev-30\ndev-60\nqa-2\nabc-123\n')
  await clock.advance(4000)
  expect(await row()).toMatch(/║ checkout +held by dev #7 · you are 5 of 5 in the queue +║▓$/)

  // The checkout freed and kept for this session, the first of the four left.
  files.set('repos/acme_shop/checkout', '')
  files.set('repos/acme_shop/checkout.queue', 'abc-123\nqa-70\ndev-30\ndev-60\n')
  await clock.advance(4000)
  expect(await row()).toMatch(/║ checkout +free · you are 1 of 4 in the queue +║▓$/)
})

test('a review or a QA outcome counts for the worktree HEAD only', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  seeded(on, {
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000, status: 'In review', review: true, qa: true, runs: null }),
    // Both for the head before the last commit.
    'repos/acme_shop/review/42': 'old456\t2026-11-27T09:00:00Z\tthe code holds',
    'repos/acme_shop/qa/42': 'pass\told456',
  })
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +code review not passed · QA needed +║▓$/)
  await ui.unmount()
})

test('an issue without the label review shows no code review; one with it, or a read with no label review yet, not passed', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const files = seeded(on, {
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000, status: 'In progress', review: false, qa: false, runs: null }),
  })
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  let ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +no code review · no QA +║▓$/)
  await ui.unmount()

  // The tech lead added the label review.
  files.set('sessions/abc-123/github', JSON.stringify({ at: NOW / 1000, status: 'In progress', review: true, qa: false, runs: null }))
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +code review not passed · no QA +║▓$/)
  await ui.unmount()

  // A read an older version kept, with no label review in it.
  files.set('sessions/abc-123/github', JSON.stringify({ at: NOW / 1000, status: 'In progress', qa: false, runs: null }))
  await clock.advance(4000)
  ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +code review not passed · no QA +║▓$/)
  await ui.unmount()
})

test('the review and the QA, taken on the branch, show before the push', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  seeded(on, {
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000, status: 'In progress', qa: true, runs: null }),
    // Keyed by the issue, for the worktree's HEAD.
    'repos/acme_shop/review/42': 'abc123def\t2026-11-27T09:00:00Z\tthe code holds',
    'repos/acme_shop/qa/42': 'pass\tabc123def',
  })
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /^PUSH / }))?.text).toBe('PUSH    none yet')
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +code review passed · QA passed +║▓$/)
  await ui.unmount()
})

test('a code review or a QA asked for and taken shows as asked, whatever head it is on', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  seeded(on, {
    'sessions/abc-123/github': JSON.stringify({ at: NOW / 1000, status: 'In progress', qa: true, runs: null }),
    // A reviewer took the request; the QA agent of an earlier round, woken again, took its own.
    'repos/acme_shop/review/42': 'reviewing\told456\t42\tabc-123\t42-checkout-page',
    'repos/acme_shop/qa/42': 'testing\told456\t42\tabc-123\t42-checkout-page',
  })
  engine(on)

  await $.session.start(START)
  await clock.advance(2000)
  const ui = await $.ui.mount({ ...PANE, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /║ review/ }))?.text).toMatch(/║ review +code review asked · QA asked +║▓$/)
  await ui.unmount()
})

test('/team opens the pane in a developer session; a QA agent or a spike has none', async ($, on) => {
  const clock = mock.clock(on, { now: NOW })
  mock.env(on, { HOME: '/home/u' })
  const files = seeded(on, {
    'sessions/abc-123/role': 'qa',
    'sessions/abc-123/status': JSON.stringify({ role: 'qa', repo: 'acme/shop', issue: 42, state: 'working' }),
  })
  const { asked, opened } = engine(on)

  await $.session.start(START)
  await clock.advance(4000)
  expect(opened).toEqual([])
  expect(asked).toEqual([])

  files.set('sessions/abc-123/role', 'spike')
  files.set('sessions/abc-123/status', JSON.stringify({ role: 'spike', repo: 'acme/shop', topic: 'flaky ci', state: 'working' }))
  await clock.advance(4000)
  expect(opened).toEqual([])

  files.set('sessions/abc-123/role', 'dev')
  type Run = Parameters<typeof $.command.run>[0]
  await $.command.run({ command: 'team', args: '', origin: { kind: 'composer' } } as Run)
  expect(opened).toEqual(['team-dev'])
})
