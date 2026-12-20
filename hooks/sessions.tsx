import { atom, read, update } from 'claude-code'
import type { ApiContentBlock, ElementTable, EngineInterface, PromptSubmitResult, Register } from 'claude-code'

import type { Board, BoardCluster, BoardMachine, BoardRow, Dev, DevPr, DevRuns, DevWork } from '../types'

// Every team session's look, a tech lead's board and a developer's pane.
//
// The `team` commands and hooks write each session's status in its own folder,
// <state>/team/sessions/<session id>/status (internal/state). This module runs inside every session:
//   - between turns it gives the session the color of its state, with /color through the engine, so nothing
//     reaches the prompt box: cyan working, purple waiting on another agent, yellow waiting on the user,
//     red stuck, none when done; and the name team role asked for, with /rename. Their rows are hidden.
//   - a turn that starts means working; one that ends on an error, or a session silent for 20 minutes
//     while it should be working, means stuck. An agent whose last stop left background work of its own in
//     flight (the Stop hook's `background_tasks`) waits on it, never stuck for its silence. A done session is
//     left as it is: done is final. A wait recorded during a turn (`resume_to`: the one a woken session waited
//     in, or one team comment wrote) shows from when the turn ends, unless a `team` command set a state after
//     it. An agent whose question to someone on GitHub is not answered yet (`questions`, openOf) waits for it
//     from the turn's end, never working, whatever set its state since. The error a turn ended on is read in the
//     session's transcript, Claude Code's record of it: the usage limit, which the dispatcher does not tell the
//     tech lead of, or an API error, which it does (readError).
//     An agent's turn that ended on the context limit ("Prompt is too long") is no error: the module compacts
//     its session, as /compact does, and wakes it to go on (compactContext); a compaction that fails is stuck,
//     saying why. A tech lead's context is left as it is. After any compaction, this one included, the
//     SessionStart hook of the compaction (team hook compacted) points the session back to its role file.
//   - a session started as a repository's tech lead that starts or resumes with no record of the plugin
//     registers again (registerAgain), read from Claude Code's records of it, never from its conversation.
//   - it writes `alive` every minute (the heartbeat the `team` commands and team hook revive read) and `idle`, when
//     the last turn ended, empty during a turn.
//   - it writes `version`, the plugin version it loaded at session start, once the session's folder has a
//     `role`: at session start, or at the first tick that finds the one team role wrote. team update
//     waits for it to reach the newest version installed.
//   - between turns, when a newer version of the plugin is installed on the session's account than the one
//     it runs, it reloads the plugin in place (/reload-plugins), once per version, and does nothing more
//     between those turns; the new version's module then installs its `team` (install.sh --if-needed, which the
//     SessionStart hook runs at a start but a reload does not), has the session read its role's rules again, and
//     wakes it. A reload that fails restarts the session instead (team update restart). A session that
//     holds the main checkout reloads once it has given it back; a done session neither reloads nor restarts.
//   - between turns it wakes the session, with a prompt of its own, for what was written to it: a GitHub
//     comment (the dispatcher appends it to `wake`) it has not answered yet on GitHub (the tech lead's always
//     reach the other sessions, answered or not) and GitHub still has,
//     the main checkout freed for it (while it is still free and the session still waits in its queue), and in
//     a tech lead the messages other repositories left in its inbox
//     (team tell). A session outside the team runs nothing. In a tech lead it records each comment it delivered
//     in the repository's `seen`, as team mentions does for each one it lists: a write to the asker
//     answers a question only once the question has reached the tech lead. A done session is never woken: the
//     lines that wait for it are dropped.
//   - in a tech lead that holds for the user in its chat, or is busy in a turn, the agents' comments written to
//     it go into the conversation as a note instead ($.session.append), which the model reads at its next
//     request: no new turn. So do, in any other session busy in a turn (not done), the comments written to it,
//     the user's too. A session whose prompt from the module (a wake) is on its way to its turn, which starts
//     once the prompt's hooks have run, is busy too: comments written to it seconds apart reach it together,
//     never in a wake of their own after that turn. One counts as delivered, and in a tech lead `seen`, once a
//     request of the main loop carries it. A note still waiting for its request when the process ends goes with
//     it: the new process reads it back as not carried, and a wake delivers its comment.
//   - a session whose turn ended on an API error, the usage limit among them, is alive and waits: it wakes it
//     once the limit has reset, at the reset time the dispatcher reads for the board's usage line, the first
//     one found after the stop and kept for it, or 5 hours after the stop while none is found; once per stop,
//     in every role; a done one, never.
//   - a prompt the user writes to a team session means working with them, whatever it waited on; a done
//     session is left as it is.
//   - in a tech lead it draws the board (/team opens it): the agents of the repository on every machine of the
//     cluster, grouped by state, one line each with its stage, how long it has been in its state and its machine;
//     a CLUSTER box with the machines as the machine's daemon (team daemon, a user service) writes them
//     (cluster/cluster.json): each one's status, load, this repository's issues and its checkout, and, when it has
//     no workspace trust on this repository, one short line that says so and points to team cluster list, the only
//     place with the command that gives it; or, while the daemon does not run, a red row a click starts it with; and a summary with the developers at work, its queue, its default branch's
//     CI, the model and the plan usage. In a session not registered as a tech lead the board says it does not know
//     the repository, and how to register.
//   - in a developer it draws the developer's pane (/team opens it), in the board's look: its issue and the
//     issue's own GitHub status, its branch with its pushed head, its push to the default branch (team push) with
//     the runs of the commit pushed, or its pull request (team merge) with its checks for an issue with the label
//     pr, its work (git in its worktree, at every refresh), its state, and a summary
//     with the checkout, the reviews, the default branch's CI and its model. The status, the runs and the pull
//     request come from GitHub at most every 5 minutes, cached in the session's folder (`github`). A reviewer, a QA agent or a
//     spike has none.
//   - a tech lead looks every 30 minutes for a newer version of the plugin, published on its repository's
//     default branch; the board's foot offers it, and a click runs /team:update (team update).
//   - a tech lead keeps the daemon running: stopped (a crash the service did not bring back), it starts its
//     service again; one the user stopped by hand (team daemon stop) stays stopped until the user starts it.
//     When the folder the tech lead was registered from (team role's `cwd`, the main checkout) is gone, it
//     cannot, nor can team hook revive bring it back after a restart: the board says so, and each start it
//     cannot make is a toast, both saying to run /team:tech-lead from the repository's main checkout.

const TICK_MS = 2000
const ALIVE_EVERY_TICKS = 30
const BOARD_EVERY_TICKS = 2
const ALTERNATE_S = 4
const DISPATCHER_START_MS = 30000
const DISPATCHER_ALIVE_S = 660
// A daemon the tech lead could not start is tried again after this long.
const DISPATCHER_RETRY_S = 300
const UPDATE_CHECK_MS = 30 * 60 * 1000
const UPDATE_START_MS = 30000
// The install of the plugin's `team` after a reload (reloadedPrompt) gets as long as the SessionStart hook's (hooks.json).
const INSTALL_MS = 120000
const STUCK_AFTER_S = 20 * 60
// A wake waits until the model has been stopped for this long.
const WAKE_QUIET_S = 5
// What a session stopped on the usage limit is woken with, once the limit has reset.
const LIMIT_WAKE = 'The usage limit has reset: go on where you stopped.'
// A session stopped on the usage limit with no reset found for the stop is woken this long after it: the
// longest the 5-hour window lasts.
const LIMIT_LONGEST_S = 5 * 60 * 60
// The stuck detail of a turn that ended on an error, until the error is read in the session's transcript
// (readError), then the usage limit or an API error: the dispatcher tells the tech lead of an API error, not of
// the other two.
const ERROR_UNREAD = 'API error or usage limit'
const USAGE_LIMIT = 'usage limit'
const API_ERROR = 'API error'
// The text of the API error a turn ends on when the conversation no longer fits the model's context, as Claude Code
// records it in the transcript, with the error `invalid_request`.
const PROMPT_TOO_LONG = 'Prompt is too long'
// The detail of an agent whose turn ended on the context limit, until its session is compacted (compactContext).
const COMPACTING = 'compacting its context'
// The stuck detail of an agent whose compaction failed, before its reason.
const CONTEXT_LIMIT = 'context limit reached: the compaction failed'
// What an agent is woken with once its session is compacted. It names no role file: the compaction runs the
// SessionStart hook with the source compact, as /compact does, and that hook (team hook compacted) points the
// session back to its role file, so the agent is told once.
const COMPACTED_WAKE = 'Your context was compacted: go on where you stopped.'
// An API error entry of the transcript stamped this close to the failure is the failure's own.
const ERROR_ENTRY_S = 60
// With no such entry this long after the failure, the cause is an API error.
const ERROR_ENTRY_WAIT_S = 120
// The bytes read at each end of a transcript for its records: the newest entries at its end, the first ones at
// its start. The engine reads at most 4 MiB at once.
const TRANSCRIPT_PART_BYTES = 256 * 1024
// The name the plugin gives a repository's tech lead (team role, /rename): "<repository> · tech lead".
const TECH_LEAD_NAME = /^[^·]+ · tech lead$/
// The tech lead's skill, as Claude Code records its invocation in the transcript: a user entry whose content is
// the command's record, `<command-message>team:tech-lead</command-message>` then this.
const TECH_LEAD_SKILL = '<command-name>/team:tech-lead</command-name>'
// team role gets this long to register a tech lead again.
const ROLE_MS = 30000
// A tech lead the user comes back to after this long hears that its inbox holds messages.
const INBOX_PAUSE_S = 15 * 60
const EXPECT_MS = 15000
const PANE = 'team-board'
const DEV_PANE = 'team-dev'
// A developer reads the issue's status and its push's runs, or its pull request, from GitHub at most this often: every machine
// shares one account and its hourly API allowance.
const GITHUB_EVERY_S = 5 * 60
const GITHUB_TIMEOUT_MS = 30000
const GIT_TIMEOUT_MS = 10000
const COLORS: Record<string, string> = { working: 'cyan', others: 'purple', you: 'yellow', stuck: 'red', idle: 'green', done: 'default' }
const IDLE_DETAIL = 'waiting for work'
// The board of a session that is no tech lead.
const UNREGISTERED = "This session is not registered as a repository's tech lead, so the board does not know its repository. To register it, run /team:tech-lead."
// The board: the agents grouped by state, in this order, each name on the background of its state.
const GROUPS: { state: string; title: string }[] = [
  { state: 'you', title: 'WAITING ON YOU' },
  { state: 'working', title: 'WORKING' },
  { state: 'others', title: 'WAITING ON OTHERS' },
  { state: 'stuck', title: 'STUCK' },
  { state: 'idle', title: 'IDLE' },
]
const BACKGROUNDS: Record<string, { bg: string; fg: string }> = {
  you: { bg: 'yellow', fg: 'black' },
  working: { bg: 'cyan', fg: 'black' },
  // The purple Claude Code gives an agent in the agent list (dark theme), not the terminal's magenta, which draws pink.
  others: { bg: '#827dbd', fg: 'white' },
  stuck: { bg: 'red', fg: 'white' },
  idle: { bg: 'green', fg: 'black' },
}
const ORDER: Record<string, number> = { 'tech-lead': 0, dev: 1, review: 2, qa: 3, spike: 4 }
// What a developer's pane writes before how long it has been in its state: "waiting 9m", "working 1h20m".
const VERBS: Record<string, string> = { you: 'waiting', others: 'waiting', working: 'working', stuck: 'stuck', idle: 'idle' }
// The daemon writes the cluster (cluster/cluster.json) every 10 seconds: missing, or older than this, it does
// not run.
const CLUSTER_FRESH_S = 60

const board = atom(
  { plugin: 'team', key: 'board' } as const,
  { repo: '', rows: [], summary: null, cluster: { running: false, machines: [] }, cwdGone: '', updated: 0 },
  { shape: 'board-11' },
)

// A developer's pane, refreshed with the board's rhythm.
const dev = atom(
  { plugin: 'team', key: 'dev' } as const,
  { repo: '', issue: 0, title: '', branch: '', head: '', status: '', push: null, byPr: false, pr: null, read: 0, work: null, state: '', detail: '', since: 0, checkout: '', review: '', ci: '', updated: 0 },
  { shape: 'dev-3' },
)

// The plugin's newest published version, when newer than the one running: the board's foot offers it.
const latest = atom({ plugin: 'team', key: 'latest' } as const, '')
// This session's model, as /model shows it: the tech lead's, which the user picks, in the board's summary.
const model = atom({ plugin: 'team', key: 'model' } as const, '')
// The effort its last request to the model carried ('' before the first, or on a model without effort).
const effort = atom({ plugin: 'team', key: 'effort' } as const, '')
// Whether the module already started in this process: a reload keeps it, a new process (a restart, a resume)
// starts without it.
const loaded = atom({ plugin: 'team', key: 'loaded' } as const, false)
// How much background work (shells, subagents, monitors, workflows) Claude Code said was in flight, running or
// pending, at the last stop of an agent's turn: the Stop hook's `background_tasks`. A turn that starts sets it back to
// none, and its stop records it again. A reload keeps it; a new process starts with none, the old one's work gone
// with it.
const background = atom({ plugin: 'team', key: 'background' } as const, 0)
let lastEffort: string | undefined
let updateCheckedAt = 0
let isStartingUpdate = false

let stateRoot: string | undefined
let dataRoot: string | undefined
// The inbox messages already told to this tech lead.
let toldInbox = new Set<string>()
let isBusy = false
// The prompts the module submitted (a wake, the usage limit's, the reload's) whose turn has not started yet: the
// engine runs a prompt's hooks before its turn starts, the settings' UserPromptSubmit ones among them, which can
// take seconds. Meanwhile the session counts as busy: a wake then would wait, queued, for the end of the turn the
// first prompt starts, and reach the session only after it acted; what is written to it goes into its
// conversation as a note instead, which that turn's first request carries (submit).
let entering = 0
// An agent's session being compacted (compactContext): busy too, so nothing else is submitted to it meanwhile and
// what is written to it goes in as a note, which the turn of the wake that follows carries.
let isCompacting = false
let isSyncing = false
let isStartingDispatcher = false
let dispatcherTriedAt = 0
let isPaneOpened = false
let ticks = 0
const applied = new Map<string, string>()
let expected: { command: string; args: string; until: number }[] = []
const hidden: string[] = []

type Status = {
  role?: string
  repo?: string
  name?: string
  issue?: number
  title?: string
  topic?: string
  place?: string
  state?: string
  detail?: string
  since?: number
  busy_until?: number
  stage?: string
  branch?: string
  // The commit team push pushed to the default branch.
  pushed?: string
  resume_to?: { state: string; detail: string; since: number }
  asked_on?: string | null
  waits_on?: string
}

// How long after a question, in seconds, an --fyi may have been written by someone who had not read it
// (internal/cli/questions.go).
const CROSSING_S = 60

// The detail a turn that starts gives; a turn that ends with it untouched changed nothing.
const TURN_DETAIL = 'at work'

// Submits a prompt of the module's own, a turn of its own once the session is idle: the session counts as busy
// until the call resolves (entering), which it does once the prompt entered and its turn started, or it waits
// behind the running one, or it was dropped.
function submit($: EngineInterface, text: string): Promise<PromptSubmitResult> {
  entering++
  const sent = $.prompt.submit({ text })
  const entered = () => {
    entering = Math.max(0, entering - 1)
  }
  void sent.then(entered, entered)
  return sent
}

// Whether the session is busy: in a turn, a prompt of the module's on its way to one (entering), or being compacted
// (isCompacting).
function isBusyNow(): boolean {
  return isBusy || entering > 0 || isCompacting
}

async function rootOf($: EngineInterface): Promise<string> {
  if (stateRoot === undefined) {
    const state = (await $.env.get('XDG_STATE_HOME')) || `${(await $.env.get('HOME')) ?? ''}/.local/state`
    stateRoot = `${state}/team`
  }
  return stateRoot
}

async function dataOf($: EngineInterface): Promise<string> {
  if (dataRoot === undefined) {
    const data = (await $.env.get('XDG_DATA_HOME')) || `${(await $.env.get('HOME')) ?? ''}/.local/share`
    dataRoot = `${data}/team`
  }
  return dataRoot
}

// The messages other repositories left for this repository's tech leads (team tell), unread.
async function inboxOf($: EngineInterface, repo: string): Promise<string[]> {
  try {
    const entries = await $.fs.list(`${await dataOf($)}/inbox/${repo.replace('/', '_')}/new`)
    return entries.filter(entry => entry.kind === 'file').map(entry => entry.name)
  } catch {
    return []
  }
}

async function folderOf($: EngineInterface): Promise<string> {
  return `${await rootOf($)}/sessions/${await $.session.id()}`
}

async function readText($: EngineInterface, path: string): Promise<string> {
  try {
    return (await $.fs.read(path)).trim()
  } catch {
    return ''
  }
}

// Writes a file in one step, as the `team` commands do (internal/state): the whole text to a temporary file beside it, named
// for this write alone, then moved onto the file. A plain $.fs.write is not one step: a reader
// (team checkout-scheduler or team hook revive reading `alive`, a `team` command reading `status`) can find the file empty or part
// written. Every write of the module goes through here. A write that fails takes its temporary file away.
async function writeText($: EngineInterface, path: string, text: string): Promise<void> {
  const temporary = `${path}.${crypto.randomUUID()}.tmp`
  try {
    await $.fs.write(temporary, text)
    await $.fs.rename(temporary, path)
  } catch (err) {
    await $.fs.remove(temporary).catch(() => undefined)
    throw err
  }
}

async function readStatus($: EngineInterface, folder: string): Promise<Status> {
  try {
    return JSON.parse(await $.fs.read(`${folder}/status`)) as Status
  } catch {
    return {}
  }
}

// Changes the session's own state the way the `team` commands' state.Set does: a done session stays done, and the
// wait a turn's end would put back (resume_to) goes with whom it waited on.
async function setState($: EngineInterface, folder: string, state: string, detail: string): Promise<void> {
  const status = await readStatus($, folder)
  if (status.state === 'done' && state !== 'done') {
    return
  }
  const now = Math.floor((await $.clock.now()) / 1000)
  if (status.state !== state || status.detail !== detail) {
    status.since = now
  }
  status.state = state
  status.detail = detail
  delete status.waits_on
  delete status.resume_to
  await writeText($, `${folder}/status`, `${JSON.stringify(status)}\n`)
}

async function runCommand($: EngineInterface, command: string, args: string): Promise<void> {
  try {
    await $.command.run({ command, args })
  } catch (err) {
    $.ui.log(`/${command} ${args}: ${String(err)}`)
  }
}

// Applies a /color or /rename once, hiding its rows.
async function apply($: EngineInterface, key: string, command: string, value: string, now: number): Promise<void> {
  if (value === '' || applied.get(key) === value) {
    return
  }
  applied.set(key, value)
  expected.push({ command, args: value, until: now + EXPECT_MS })
  hidden.push(`${command} ${value}`)
  hidden.splice(0, Math.max(0, hidden.length - 50))
  await runCommand($, command, value)
}

async function markTurn($: EngineInterface, isRunning: boolean): Promise<void> {
  try {
    const folder = await folderOf($)
    const role = await readText($, `${folder}/role`)
    if (role === '') {
      return
    }
    const now = Math.floor((await $.clock.now()) / 1000)
    await writeText($, `${folder}/idle`, isRunning ? '' : `${now}\n`)
    const open = isRunning ? [] : await openOf($, folder)
    const status = await readStatus($, folder)
    if (isRunning) {
      // A turn that starts ends a stop on the usage limit: a turn that stops on it again records a new one.
      if ((await readText($, `${folder}/limited`)) !== '') {
        await writeText($, `${folder}/limited`, '')
      }
      if (status.state === 'you' || status.state === 'others') {
        // Woken while it waits: working for this turn, and back to the wait when the turn ends with no
        // `team` command having set a state (an answer that is not there yet, a look at the issue).
        status.resume_to = { state: status.state, detail: status.detail ?? '', since: status.since ?? now }
        status.state = 'working'
        status.detail = TURN_DETAIL
        status.since = now
        await writeText($, `${folder}/status`, `${JSON.stringify(status)}\n`)
      } else if (status.state !== 'working' && status.state !== 'done') {
        await setState($, folder, 'working', TURN_DETAIL)
      }
    } else {
      const before = JSON.stringify(status)
      // The wait kept for the turn's end: the one it was woken in, or one team comment recorded during the
      // turn. A `team` command that set a state after it took it away (state.Set, setState); a done session
      // stays done.
      if (status.resume_to !== undefined) {
        const back = status.resume_to
        delete status.resume_to
        if (status.state !== 'done') {
          status.state = back.state
          status.detail = back.detail
          status.since = back.since
        }
      }
      // An agent whose question is still open waits for it, whatever set its state since it asked: its silence is
      // that wait. The last one asked, when several are.
      const question = open.at(-1)
      if (status.state === 'working' && question !== undefined) {
        status.state = 'others'
        status.detail = `waits for ${question.to}: ${question.text}`
        status.since = question.time
        status.waits_on = question.to
      }
      // A tech lead whose turn ends with nothing in progress, no question for the user and nobody to wait
      // on, waits for work: idle (green). A question team hook asks finds afterwards turns it yellow anyway.
      if (role === 'tech-lead' && status.state === 'working' && (status.busy_until ?? 0) < now) {
        status.state = 'idle'
        status.detail = IDLE_DETAIL
        status.since = now
      }
      if (JSON.stringify(status) !== before) {
        await writeText($, `${folder}/status`, `${JSON.stringify(status)}\n`)
      }
    }
  } catch (err) {
    $.ui.log(`turn: ${String(err)}`)
  }
}

// What the user does when the folder a tech lead was registered from is gone.
const REGISTER_AGAIN = "Run /team:tech-lead from the repository's main checkout."

// The folder this session was registered from (team role's `cwd`, a tech lead's main checkout) when it is no longer
// there (moved or removed): nothing started from it can run, and team hook revive cannot bring the session back after a
// restart. '' while it is there, when none is recorded, or when it cannot be told.
async function goneCwdOf($: EngineInterface, folder: string): Promise<string> {
  const cwd = await readText($, `${folder}/cwd`)
  if (cwd === '') {
    return ''
  }
  try {
    return (await $.fs.exists(cwd)) ? '' : cwd
  } catch {
    return ''
  }
}

// Starts the daemon on this machine, which runs this repository's cycle and writes the cluster, when the user
// clicks the CLUSTER box's red row on the board or the tech lead finds it stopped: its user service (team daemon
// start), which goes on after this session ends. From a folder that is gone it cannot: a toast says so and what
// to do.
async function startDispatcher($: EngineInterface): Promise<void> {
  if (isStartingDispatcher) {
    return
  }
  isStartingDispatcher = true
  try {
    const folder = await folderOf($)
    const gone = await goneCwdOf($, folder)
    if (gone !== '') {
      $.ui.toast(`The dispatcher cannot start from the folder this tech lead was registered from, which is gone: ${gone}. ${REGISTER_AGAIN}`)
      return
    }
    const cwd = (await readText($, `${folder}/cwd`)) || (await $.session.cwd())
    const ran = await $.process.run(['team', 'daemon', 'start'], { cwd, timeoutMs: DISPATCHER_START_MS })
    $.ui.toast((ran.exitCode === 0 ? ran.stdout : ran.stderr || ran.stdout).trim() || 'daemon: no answer')
    const status = await readStatus($, folder)
    if (status.repo) {
      await refreshBoard($, status.repo)
    }
  } catch (err) {
    $.ui.log(`dispatcher: ${String(err)}`)
    $.ui.toast('the daemon did not start: see its log, cluster/daemon.log in the state folder')
  } finally {
    isStartingDispatcher = false
  }
}

// A tech lead keeps the daemon running on this machine, which runs its repository's cycle: with no recent
// cycle of the repository, it starts the daemon's service again, at most once every few minutes. One the user
// stopped by hand (cluster/stopped, which a start by hand removes) stays stopped: the user starts it again.
async function keepDispatcher($: EngineInterface, repo: string, nowMs: number): Promise<void> {
  const root = await rootOf($)
  const lastCycle = Number(await readText($, `${root}/repos/${repo.replace('/', '_')}/dispatcher.alive`)) || 0
  if (Math.floor(nowMs / 1000) - lastCycle <= DISPATCHER_ALIVE_S) {
    return
  }
  if ((await readText($, `${root}/cluster/stopped`)) !== '' || nowMs - dispatcherTriedAt < DISPATCHER_RETRY_S * 1000) {
    return
  }
  dispatcherTriedAt = nowMs
  void startDispatcher($)
}

// The board's windows: dialogs of the DOS programs of the 80s and 90s (dialogRows), one for the title, one for
// the cluster and one for the summary, 2 columns in from each side of the pane. A row is a list of segments,
// each drawn with its own look.
// A segment with a press is a control: a click on it runs that action.
type Look = 'frame' | 'shadow' | 'label' | 'text' | 'strong' | 'ok' | 'warn' | 'alert'
type Press = 'start-dispatcher'
type Segment = { text: string; look: Look; press?: Press }
type Row = Segment[]

const LOOKS: Record<Look, { color?: string; dimColor?: boolean; bold?: boolean }> = {
  frame: { bold: true },
  shadow: { color: 'gray' },
  label: { dimColor: true },
  text: {},
  strong: { bold: true },
  ok: { color: 'green' },
  warn: { color: 'yellow' },
  alert: { color: 'red', bold: true },
}
const SIDE = 2
// A developer's pane: the width of its label column ("BRANCH" and a space or two).
const LABEL_WIDTH = 8

const width = (row: Row) => row.reduce((n, segment) => n + [...segment.text].length, 0)

// The title: a dialog titled TEAM (a developer's: DEV #<n>) with the project's name centered in a thin inner
// frame. Null when the pane is too narrow.
function titleRows(name: string, columns: number, title = 'TEAM'): Row[] | null {
  const inside = columns - 5 - 2 * SIDE
  const box = inside - 2
  if (box < name.length) {
    return null
  }
  const pad = Math.floor((box - name.length) / 2)
  return dialogRows(
    inside,
    SIDE,
    [
      [{ text: `┌${'─'.repeat(box)}┐`, look: 'frame' }],
      [
        { text: '│', look: 'frame' },
        { text: ' '.repeat(pad), look: 'text' },
        { text: name, look: 'strong' },
        { text: ' '.repeat(box - pad - name.length), look: 'text' },
        { text: '│', look: 'frame' },
      ],
      [{ text: `└${'─'.repeat(box)}┘`, look: 'frame' }],
    ],
    title,
  )
}

// wrap <text> <width>: the text in lines of at most that many characters, at spaces when it can.
function wrap(text: string, max: number): string[] {
  const lines: string[] = []
  let line = ''
  for (const word of text.split(/\s+/).filter(Boolean)) {
    let rest = word
    while ([...rest].length > max) {
      if (line !== '') {
        lines.push(line)
        line = ''
      }
      lines.push(rest.slice(0, max))
      rest = rest.slice(max)
    }
    if (line === '') {
      line = rest
    } else if ([...line].length + 1 + [...rest].length <= max) {
      line = `${line} ${rest}`
    } else {
      lines.push(line)
      line = rest
    }
  }
  lines.push(line)
  return lines
}

// wrapParts <parts> <width>: the parts joined by " · " in lines of at most that many characters, broken only
// between two parts (the " ·" left at the end of the line), a part longer than a line wrapped at its spaces.
function wrapParts(parts: string[], max: number): string[] {
  const lines: string[] = []
  let line = ''
  parts.forEach((part, i) => {
    const piece = i < parts.length - 1 ? `${part} ·` : part
    const joined = line === '' ? piece : `${line} ${piece}`
    if ([...joined].length <= max) {
      line = joined
      return
    }
    if (line !== '') {
      lines.push(line)
    }
    const pieces = wrap(piece, max)
    line = pieces.pop() ?? ''
    lines.push(...pieces)
  })
  lines.push(line)
  return lines
}

// cut <text> <width>: the text on one line of at most that many characters, an ellipsis at its end when cut.
function cut(text: string, max: number): string {
  const chars = [...text]
  return chars.length <= max ? text : `${chars.slice(0, Math.max(0, max - 1)).join('')}…`
}

// dialogRows <inside width> <left margin> <rows> <title>: a dialog of the DOS programs of the 80s and 90s,
// one double frame with its title centered in the top border, a clean inside with a space of margin, and a
// drop shadow; 5 columns wider than its inside, after the margin.
function dialogRows(inside: number, left: number, content: Row[], title: string): Row[] {
  const margin: Segment = { text: ' '.repeat(left), look: 'text' }
  const across = inside + 2
  const before = Math.max(1, Math.floor((across - title.length - 2) / 2))
  const after = Math.max(1, across - title.length - 2 - before)
  return [
    [
      margin,
      { text: `╔${'═'.repeat(before)} `, look: 'frame' },
      { text: title, look: 'strong' },
      { text: ` ${'═'.repeat(after)}╗`, look: 'frame' },
    ],
    ...content.map((row): Row => [
      margin,
      { text: '║ ', look: 'frame' },
      ...row,
      { text: ' '.repeat(Math.max(0, inside - width(row))), look: 'text' },
      { text: ' ║', look: 'frame' },
      { text: '▓', look: 'shadow' },
    ]),
    [margin, { text: `╚${'═'.repeat(across)}╝`, look: 'frame' }, { text: '▓', look: 'shadow' }],
    [margin, { text: ' ', look: 'text' }, { text: '▓'.repeat(across + 2), look: 'shadow' }],
  ]
}

// The summary: a dialog across the pane with 2 columns of room on each side, one
// row per item, long values wrapped inside it, never cut. Null when the pane is too narrow.
type Item = { label: string; value: string; look?: Look }

// toneLook: the look of a usage window's tone, green when it lasts, red when it runs out first.
const toneLook = (tone: string): Look => (tone === 'ok' ? 'ok' : tone === 'alert' ? 'alert' : 'text')

function summaryRows(items: Item[], columns: number): Row[] | null {
  const inside = columns - 5 - 2 * SIDE
  const room = inside - 12
  if (room < 8) {
    return null
  }
  const content: Row[] = []
  for (const item of items) {
    wrap(item.value, room).forEach((part, i) => {
      content.push([
        { text: (i === 0 ? item.label : '').padEnd(11), look: 'label' },
        { text: ' ', look: 'text' },
        { text: part, look: item.look ?? 'text' },
      ])
    })
  }
  return dialogRows(inside, SIDE, content, 'SUMMARY')
}

// What the CLUSTER box says of a machine: its status and since when, in its look (on green, paused yellow, gone
// red), and its lines, each the list of its parts, always in this order, a line with nothing to show left out:
// that status, here and scheduler; its CPU and RAM, then its GPU and VRAM when its presence carries them (its GPU
// alone for one without video memory of its own, an Intel one), none for a gone machine; this repository's issues
// on it, being finished on a paused one, kept by a gone one; its checkout, its holder or free and who is queued,
// none for a gone machine or one with no session of the repository; and, when it has no workspace trust on this
// repository, that it gets none of its issues for that and where to look, team cluster list, which alone gives the
// command: a short line a narrow box keeps readable.
type ClusterEntry = { name: string; status: string; look: Look; lines: string[][] }

const STATUS_LOOKS: Record<string, Look> = { on: 'ok', paused: 'warn', gone: 'alert' }
const ISSUES_ON: Record<string, string> = { on: '', paused: 'finishing ', gone: 'keeps ' }

function clusterEntries(cluster: BoardCluster, now: number): ClusterEntry[] {
  return cluster.machines.map(machine => {
    const status = machine.status === 'on' || machine.since <= 0 ? machine.status : `${machine.status} ${age(machine.since, now)}`
    const head = [status]
    if (machine.here) {
      head.push('here')
    }
    if (machine.scheduler) {
      head.push('scheduler')
    }
    const lines = [head]
    if (machine.status !== 'gone' && machine.cpu !== null && machine.ram !== null) {
      const load = [`CPU ${Math.round(machine.cpu)}%`, `RAM ${Math.round(machine.ram)}%`]
      if (machine.gpu !== null) {
        load.push(`GPU ${Math.round(machine.gpu)}%`)
        if (machine.vram !== null) {
          load.push(`VRAM ${Math.round(machine.vram)}%`)
        }
      }
      lines.push(load)
    }
    if (machine.issues.length > 0) {
      lines.push([`${ISSUES_ON[machine.status] ?? ''}${machine.issues.join(' ')}`])
    }
    if (machine.status !== 'gone' && machine.checkout !== null) {
      const checkout = [`checkout ${machine.checkout.holder || 'free'}`]
      if (machine.checkout.queue.length > 0) {
        checkout.push(`queued: ${machine.checkout.queue.join(', ')}`)
      }
      lines.push(checkout)
    }
    if (machine.trust !== '') {
      lines.push(['no issues here: no workspace trust', 'see team cluster list'])
    }
    return { name: machine.name, status, look: STATUS_LOOKS[machine.status] ?? 'text', lines }
  })
}

// The row the CLUSTER box shows while the daemon does not run: a control that starts it.
const DAEMON_STOPPED = 'daemon stopped · click to start'

// The cluster: a dialog like the summary, one entry per machine, its name in the label column (as wide as the
// longest name), each of its lines on a row of its own whatever the width, one longer than the room wrapped on
// rows of its own between its parts, never cut. While the daemon does not run, one red row, a control that
// starts it. Null when the pane is too narrow.
function clusterRows(cluster: BoardCluster, columns: number, now: number): Row[] | null {
  const inside = columns - 5 - 2 * SIDE
  if (!cluster.running) {
    return inside < DAEMON_STOPPED.length ? null : dialogRows(inside, SIDE, [[{ text: DAEMON_STOPPED, look: 'alert', press: 'start-dispatcher' }]], 'CLUSTER')
  }
  const entries = clusterEntries(cluster, now)
  const label = Math.max(11, ...entries.map(entry => [...entry.name].length))
  const room = inside - label - 1
  if (room < 8) {
    return null
  }
  const content: Row[] = []
  const lead = (name: string): Row => [
    { text: name.padEnd(label), look: 'label' },
    { text: ' ', look: 'text' },
  ]
  for (const entry of entries) {
    entry.lines.forEach((line, l) => {
      wrapParts(line, room).forEach((part, i) => {
        const first = l === 0 && i === 0
        // The status opens the entry's first row, in its look, when the wrap left it whole there.
        const head = first && part.startsWith(entry.status) ? entry.status : ''
        content.push([
          ...lead(first ? entry.name : ''),
          ...(head === '' ? [] : [{ text: head, look: entry.look }]),
          { text: part.slice(head.length), look: 'text' },
        ])
      })
    })
  }
  return dialogRows(inside, SIDE, content, 'CLUSTER')
}

// The elements a pane draws with, on any surface.
type Ui = Pick<ElementTable, 'Box' | 'Text' | 'Button' | 'Link'>

function segmentOf(ui: Ui, segment: Segment, key: string) {
  const { Text } = ui
  return (
    <Text key={key} {...LOOKS[segment.look]}>
      {segment.text}
    </Text>
  )
}

// A row holding a control is laid out in a row of its parts, the control a Button around its text.
function drawRows($: EngineInterface, ui: Ui, rows: Row[], key: string) {
  const { Box, Text, Button } = ui
  return rows.map((row, i) =>
    row.some(segment => segment.press !== undefined) ? (
      <Box key={`${key}-${i}`} flexDirection="row">
        {row.map((segment, j) =>
          segment.press === 'start-dispatcher' ? (
            <Button key={`${key}-${i}-${j}`} plain onPress={() => startDispatcher($)}>
              {segmentOf(ui, segment, `${key}-${i}-${j}-text`)}
            </Button>
          ) : (
            segmentOf(ui, segment, `${key}-${i}-${j}`)
          ),
        )}
      </Box>
    ) : (
      <Text key={`${key}-${i}`}>{row.map((segment, j) => segmentOf(ui, segment, `${key}-${i}-${j}`))}</Text>
    ),
  )
}

function age(since: number, now: number): string {
  const minutes = Math.max(0, Math.floor((now - since) / 60))
  return minutes < 60 ? `${minutes}m` : `${Math.floor(minutes / 60)}h${minutes % 60 === 0 ? '' : `${minutes % 60}m`}`
}

// The cluster as this machine's daemon writes it, cluster/cluster.json (team daemon): every member with its
// status and its last presence. A reader ignores what it does not know.
type ClusterFile = {
  updated?: number
  here?: string
  members?: {
    machine?: string
    peer?: string
    status?: string
    since?: number
    here?: boolean
    scheduler?: boolean
    presence?: {
      cpu?: number
      ram?: number
      gpu?: number
      vram?: number
      repos?: {
        repo?: string
        sessions?: { role?: string; issue?: string; state?: string; stage?: string; since?: number; detail?: string }[]
        checkout?: { holder?: string; queue?: string[] }
      }[]
    }
    no_trust?: { repo?: string; command?: string }[]
  }[]
}

// The cluster for the board of a repository: whether the daemon runs (cluster.json written in the last minute),
// its machines with this repository's issues and checkout on each and the command that gives the workspace trust
// on it to one without it, this machine's name, and the agents of this
// repository on the other machines not gone, their tech leads left out. While the daemon does not run, no
// machine and no agent of another one: what it last wrote is no longer so.
async function clusterOf($: EngineInterface, root: string, repo: string, now: number): Promise<{ cluster: BoardCluster; here: string; agents: BoardRow[] }> {
  let file: ClusterFile = {}
  try {
    file = JSON.parse(await $.fs.read(`${root}/cluster/cluster.json`)) as ClusterFile
  } catch {
    file = {}
  }
  const here = file.here ?? ''
  if (now - (file.updated ?? 0) > CLUSTER_FRESH_S) {
    return { cluster: { running: false, machines: [] }, here, agents: [] }
  }
  const machines: BoardMachine[] = []
  const agents: BoardRow[] = []
  for (const member of file.members ?? []) {
    const name = member.machine ?? '?'
    const status = member.status ?? 'gone'
    const load = (member.presence?.repos ?? []).find(entry => (entry.repo ?? '').toLowerCase() === repo.toLowerCase())
    const sessions = (load?.sessions ?? []).filter(session => session.state !== 'done')
    const numbers = [...new Set(sessions.map(session => session.issue ?? '').filter(issue => issue !== ''))]
    numbers.sort((a, b) => a.localeCompare(b, undefined, { numeric: true }))
    machines.push({
      name,
      status,
      since: member.since ?? 0,
      here: member.here === true,
      scheduler: member.scheduler === true,
      cpu: member.presence ? (member.presence.cpu ?? 0) : null,
      ram: member.presence ? (member.presence.ram ?? 0) : null,
      gpu: member.presence?.gpu ?? null,
      vram: member.presence?.vram ?? null,
      issues: numbers.map(issue => `#${issue}`),
      checkout: load ? { holder: load.checkout?.holder ?? '', queue: load.checkout?.queue ?? [] } : null,
      trust: (member.no_trust ?? []).find(entry => (entry.repo ?? '').toLowerCase() === repo.toLowerCase())?.command ?? '',
    })
    if (member.here === true || status === 'gone') {
      continue
    }
    sessions.forEach((session, i) => {
      const role = session.role ?? ''
      if (role === '' || role === 'tech-lead') {
        return
      }
      agents.push({
        id: `${member.peer ?? name}-${i}`,
        label: role === 'spike' ? 'spike' : `${role} #${session.issue ?? '?'}`,
        role,
        state: session.state ?? 'working',
        stage: session.stage ?? '',
        detail: session.state === 'stuck' ? (session.detail ?? '') : '',
        since: session.since ?? 0,
        machine: name,
      })
    })
  }
  return { cluster: { running: true, machines }, here, agents }
}

async function refreshBoard($: EngineInterface, repo: string): Promise<void> {
  const root = await rootOf($)
  const now = Math.floor((await $.clock.now()) / 1000)
  const { cluster, here, agents } = await clusterOf($, root, repo, now)
  // The agents of this machine, from their own folders, then those of the other machines, from the cluster.
  const rows: BoardRow[] = []
  let entries: { name: string; kind: string }[] = []
  try {
    entries = (await $.fs.list(`${root}/sessions`)) as { name: string; kind: string }[]
  } catch {
    entries = []
  }
  for (const entry of entries) {
    const status = await readStatus($, `${root}/sessions/${entry.name}`)
    if (status.repo !== repo || !status.role || status.state === 'done') {
      continue
    }
    const label =
      status.role === 'tech-lead'
        ? `tech lead${status.topic ? ` ${status.topic}` : ''}`
        : status.role === 'spike'
          ? `spike ${status.topic ?? ''}`.trim()
          : `${status.role} #${status.issue ?? '?'}`
    rows.push({
      id: entry.name,
      label,
      role: status.role,
      state: status.state ?? 'working',
      stage: status.stage ?? '',
      detail: status.state === 'stuck' ? (status.detail ?? '') : '',
      since: status.since ?? 0,
      machine: here,
    })
  }
  rows.push(...agents)
  rows.sort(
    (a, b) =>
      (ORDER[a.role] ?? 9) - (ORDER[b.role] ?? 9) ||
      a.label.localeCompare(b.label, undefined, { numeric: true }) ||
      a.machine.localeCompare(b.machine),
  )
  let summary: Board['summary'] = null
  const key = repo.replace('/', '_')
  try {
    const written = JSON.parse(await $.fs.read(`${root}/repos/${key}/board.json`)) as {
      queue?: { ready?: number; next?: string; backlog?: number; questions?: number }
      ci?: string
      developers?: { busy?: number }
      usage?: { h5?: { text?: string; alt?: string; tone?: string }; d7?: { text?: string; alt?: string; tone?: string } }
    }
    summary = {
      developers: `${written.developers?.busy ?? 0} at work`,
      queue: `${written.queue?.ready ?? 0} ready · ${written.queue?.backlog ?? 0} backlog${written.queue?.next ? ` · next ${written.queue.next}` : ''}`,
      ci: written.ci ?? '?',
      usage5h: { text: written.usage?.h5?.text || 'unreadable', alt: written.usage?.h5?.alt ?? '', tone: written.usage?.h5?.tone ?? 'text' },
      usage7d: { text: written.usage?.d7?.text || 'unreadable', alt: written.usage?.d7?.alt ?? '', tone: written.usage?.d7?.tone ?? 'text' },
    }
  } catch {
    summary = null
  }
  const cwdGone = await goneCwdOf($, await folderOf($))
  await update($, board, () => ({ repo, rows, summary, cluster, cwdGone, updated: now }))
}

// How comments name a session, as the `team` commands' repo.AddressOf does: "tech lead", "dev #<n>", "review #<n>",
// "qa #<n>", "spike <topic>".
async function addressOf($: EngineInterface, id: string): Promise<string> {
  const status = await readStatus($, `${await rootOf($)}/sessions/${id}`)
  if (status.role === 'tech-lead') {
    return 'tech lead'
  }
  if (status.role === 'dev' || status.role === 'review' || status.role === 'qa') {
    return `${status.role} #${status.issue ?? '?'}`
  }
  return status.role === 'spike' ? `spike ${status.topic ?? ''}`.trim() : 'team'
}

// The main checkout's lock (team checkout-scheduler): who holds it, with as-is after its name when it took it
// as it is (its fourth line), and this session's place in its queue.
async function checkoutOf($: EngineInterface, dir: string, me: string): Promise<string> {
  const lock = (await readText($, `${dir}/checkout`)).split('\n')
  const holder = lock[0] ?? ''
  const how = lock[3] === 'as-is' ? ' as-is' : ''
  const queue = (await readText($, `${dir}/checkout.queue`)).split('\n').filter(line => line !== '')
  const held = holder === '' ? 'free' : `held by ${holder === me ? 'you' : await addressOf($, holder)}${how}`
  const place = queue.indexOf(me)
  return place < 0 ? held : `${held} · you are ${place + 1} of ${queue.length} in the queue`
}

// git <args> in the developer's worktree: what it printed, null when it failed.
async function gitOf($: EngineInterface, cwd: string, args: string[]): Promise<string | null> {
  try {
    const ran = await $.process.run(['git', ...args], { cwd, timeoutMs: GIT_TIMEOUT_MS })
    return ran.exitCode === 0 ? ran.stdout.trim() : null
  } catch {
    return null
  }
}

// The branch's work, local and read at every refresh: the commits ahead of the default branch as the
// repository's remote has it (the `remote` the `team` commands write, internal/repo), and the files and lines changed since
// the two parted. Null when git cannot tell, or the remote or the default branch is not known yet.
async function workOf($: EngineInterface, cwd: string, remote: string, base: string): Promise<DevWork | null> {
  if (remote === '' || base === '') {
    return null
  }
  const commits = await gitOf($, cwd, ['rev-list', '--count', `${remote}/${base}..HEAD`])
  const stat = await gitOf($, cwd, ['diff', '--shortstat', `${remote}/${base}...HEAD`])
  if (commits === null || stat === null) {
    return null
  }
  // " 4 files changed, 120 insertions(+), 15 deletions(-)", a part left out when it is 0, all of it when
  // nothing changed.
  const count = (pattern: RegExp) => Number(pattern.exec(stat)?.[1] ?? 0)
  return {
    commits: Number(commits) || 0,
    files: count(/(\d+) files? changed/),
    added: count(/(\d+) insertions?\(\+\)/),
    removed: count(/(\d+) deletions?\(-\)/),
  }
}

// What a developer last read from GitHub, kept in its session's folder (`github`): when, the issue's own
// status, whether the issue carries the labels review, qa and pr (each null before the first read that has it),
// the branch's newest pull request, for an issue with pr (null while it has none), and the runs of the commit it
// pushed to the default branch, with that commit (null before a read found it).
type GithubRead = {
  at: number
  status: string
  review: boolean | null
  qa: boolean | null
  byPr: boolean | null
  pr: DevPr | null
  runs: (DevRuns & { sha: string }) | null
}

async function githubOf($: EngineInterface, folder: string): Promise<GithubRead> {
  try {
    const known = JSON.parse(await $.fs.read(`${folder}/github`)) as Partial<GithubRead>
    return {
      at: Number(known.at) || 0,
      status: known.status ?? '',
      review: known.review ?? null,
      qa: known.qa ?? null,
      byPr: known.byPr ?? null,
      pr: known.pr ?? null,
      runs: known.runs ?? null,
    }
  } catch {
    return { at: 0, status: '', review: null, qa: null, byPr: null, pr: null, runs: null }
  }
}

const ISSUE_QUERY =
  'query($o: String!, $n: String!, $i: Int!) { repository(owner: $o, name: $n) { issue(number: $i) { status { name } labels(first: 30) { nodes { name } } } } }'

// One workflow run of a commit, as gh run list gives it.
type Run = { status?: string; conclusion?: string }

// The runs of a commit, judged as team main-ci does: a run failed when it completed as a failure, timed
// out, failed to start or waits for an approval; one not completed yet is running.
function runsOf(list: readonly Run[]): DevRuns {
  let failed = 0
  let pending = 0
  for (const run of list) {
    if (run.status !== 'completed') {
      pending++
    } else if (['failure', 'timed_out', 'startup_failure', 'action_required'].includes(run.conclusion ?? '')) {
      failed++
    }
  }
  return { total: list.length, failed, pending }
}

// One check of a pull request's head: a check run (status, conclusion) or a commit status (state).
type Check = { __typename?: string; status?: string; conclusion?: string; state?: string }

// The checks of a pull request's head, judged as team merge does: a check run passes when it completed with
// success, skipped or neutral, a commit status when it is a success; one not finished yet is running.
function checksOf(rollup: readonly Check[]): DevPr['checks'] {
  let failed = 0
  let pending = 0
  for (const check of rollup) {
    if (check.__typename === 'StatusContext') {
      if (check.state === 'PENDING' || check.state === 'EXPECTED') {
        pending++
      } else if (check.state !== 'SUCCESS') {
        failed++
      }
    } else if (check.status !== 'COMPLETED') {
      pending++
    } else if (!['SUCCESS', 'SKIPPED', 'NEUTRAL'].includes(check.conclusion ?? '')) {
      failed++
    }
  }
  return { total: rollup.length, failed, pending }
}

let isReadingGithub = false

// Reads from GitHub, in two calls, the issue's own status with its labels, then, for an issue with the label pr,
// its branch's newest pull request in any state, else, once the work is pushed to the default branch, the runs of
// the commit pushed, and keeps them in the session's folder with when. Whatever the outcome GitHub is not asked
// again for 5 minutes; a call that fails keeps what the last read found.
async function readGithub($: EngineInterface, folder: string, cwd: string, repo: string, issue: number, branch: string, pushed: string, now: number): Promise<void> {
  if (isReadingGithub) {
    return
  }
  isReadingGithub = true
  const known = await githubOf($, folder)
  let { status, review, qa, byPr, pr, runs } = known
  try {
    const [owner = '', name = ''] = repo.split('/')
    const asked = await $.process.run(
      ['gh', 'api', 'graphql', '-f', `query=${ISSUE_QUERY}`, '-F', `o=${owner}`, '-F', `n=${name}`, '-F', `i=${issue}`,
        '--jq', '.data.repository.issue | {status: (.status.name // ""), review: ([.labels.nodes[].name] | index("review") != null), qa: ([.labels.nodes[].name] | index("qa") != null), pr: ([.labels.nodes[].name] | index("pr") != null)}'],
      { cwd, timeoutMs: GITHUB_TIMEOUT_MS },
    )
    if (asked.exitCode === 0) {
      const answer = JSON.parse(asked.stdout) as { status?: string; review?: boolean; qa?: boolean; pr?: boolean }
      status = answer.status ?? ''
      review = answer.review ?? null
      qa = answer.qa ?? null
      byPr = answer.pr ?? null
    }
    if (byPr === true) {
      if (branch !== '') {
        const listed = await $.process.run(
          ['gh', 'pr', 'list', '--repo', repo, '--head', branch, '--state', 'all', '--limit', '1', '--json', 'number,title,url,state,statusCheckRollup'],
          { cwd, timeoutMs: GITHUB_TIMEOUT_MS },
        )
        if (listed.exitCode === 0) {
          const [newest] = JSON.parse(listed.stdout) as { number: number; title: string; url: string; state: string; statusCheckRollup?: Check[] }[]
          pr =
            newest === undefined
              ? null
              : { number: newest.number, title: newest.title, url: newest.url, state: newest.state, checks: checksOf(newest.statusCheckRollup ?? []) }
        }
      }
    } else if (pushed !== '') {
      const listed = await $.process.run(
        ['gh', 'run', 'list', '--repo', repo, '--commit', pushed, '--limit', '50', '--json', 'status,conclusion'],
        { cwd, timeoutMs: GITHUB_TIMEOUT_MS },
      )
      if (listed.exitCode === 0) {
        runs = { sha: pushed, ...runsOf(JSON.parse(listed.stdout) as Run[]) }
      }
    }
  } catch (err) {
    $.ui.log(`team: github: ${String(err)}`)
  } finally {
    try {
      await writeText($, `${folder}/github`, `${JSON.stringify({ at: now, status, review, qa, byPr, pr, runs })}\n`)
    } catch (err) {
      $.ui.log(`team: github: ${String(err)}`)
    }
    isReadingGithub = false
  }
}

// The reviews of the branch (team review, team qa), keyed by the issue: each outcome counts only for the
// worktree's HEAD, as team push and team merge want it for the head they bring to the default branch. "code review
// passed · QA needed"; "no code review" for an issue without the label review, as "no QA" without qa.
async function reviewOf($: EngineInterface, dir: string, cwd: string, issue: number, review: boolean | null, qa: boolean | null): Promise<string> {
  const head = (await gitOf($, cwd, ['rev-parse', 'HEAD'])) ?? ''
  // review/<issue>: "requested <head> ..." once asked, "reviewing <head> ..." once a reviewer took it, then
  // "<head> <time> <summary>" once it passed.
  const reviewed = issue === 0 ? '' : ((await readText($, `${dir}/review/${issue}`)).split('\t')[0] ?? '')
  const code =
    reviewed === 'requested' || reviewed === 'reviewing'
      ? 'code review asked'
      : head !== '' && reviewed === head
        ? 'code review passed'
        : review === false
          ? 'no code review'
          : 'code review not passed'
  // qa/<issue>: "requested <head> <issue> <session> <branch>" once asked, "testing ..." once a QA agent took
  // it, then "pass <head>" or "fail <head>".
  const [outcome = '', tested = ''] = issue === 0 ? [] : (await readText($, `${dir}/qa/${issue}`)).split('\t')
  let quality = qa === null ? '' : qa ? 'QA needed' : 'no QA'
  if (outcome === 'requested' || outcome === 'testing') {
    quality = 'QA asked'
  } else if ((outcome === 'pass' || outcome === 'fail') && head !== '' && tested === head) {
    quality = outcome === 'pass' ? 'QA passed' : 'QA failed'
  }
  return quality === '' ? code : `${code} · ${quality}`
}

// A developer's pane: its own status file, git in its worktree, what it last read from GitHub (asked again
// in the background once 5 minutes have passed), the checkout lock, the review and QA records and the
// default branch's CI as the dispatcher wrote it.
async function refreshDev($: EngineInterface, folder: string, status: Status, now: number): Promise<void> {
  const repo = status.repo ?? ''
  const dir = `${await rootOf($)}/repos/${repo.replace('/', '_')}`
  const cwd = (await readText($, `${folder}/cwd`)) || (await $.session.cwd())
  const branch = status.branch ?? ''
  const pushed = status.pushed ?? ''
  const github = await githubOf($, folder)
  if (repo !== '' && status.issue !== undefined && now - github.at >= GITHUB_EVERY_S) {
    void readGithub($, folder, cwd, repo, status.issue, branch, pushed, now)
  }
  const remote = await readText($, `${dir}/remote`)
  const base = await readText($, `${dir}/base`)
  const work = await workOf($, cwd, remote, base)
  // The branch's head on the remote, as git in the worktree last saw it: the remote-tracking branch, which
  // a push or a fetch moves and team push's delete removes.
  const head = remote === '' || branch === '' ? '' : ((await gitOf($, cwd, ['rev-parse', '--verify', '-q', `refs/remotes/${remote}/${branch}`])) ?? '')
  const checkout = await checkoutOf($, dir, await $.session.id())
  const review = await reviewOf($, dir, cwd, status.issue ?? 0, github.review, github.qa)
  const ci = await readText($, `${dir}/ci`)
  const next: Dev = {
    repo,
    issue: status.issue ?? 0,
    title: status.title ?? '',
    branch,
    head,
    status: github.status,
    push:
      pushed === ''
        ? null
        : { sha: pushed, base, url: repo === '' ? '' : `https://github.com/${repo}/commit/${pushed}`, runs: github.runs?.sha === pushed ? { total: github.runs.total, failed: github.runs.failed, pending: github.runs.pending } : null },
    byPr: github.byPr === true,
    pr: github.byPr === true ? github.pr : null,
    read: github.at,
    work,
    state: status.state ?? 'working',
    detail: status.detail ?? '',
    since: status.since ?? 0,
    checkout,
    review,
    ci,
    updated: now,
  }
  await update($, dev, () => next)
}

// "claude-fable-5-2" as "Fable 5.2"; anything else as it is.
function modelName(id: string): string {
  const m = /^claude-([a-z]+)-(\d+)-(\d+)/.exec(id)
  return m === null ? id : `${(m[1] ?? '').charAt(0).toUpperCase()}${(m[1] ?? '').slice(1)} ${m[2]}.${m[3]}`
}

// "Opus 5.5" and "xhigh" as "Opus 5.5 (xhigh)"; with no effort known, the model alone.
function withEffort(name: string, level: string): string {
  return level === '' ? name : `${name} (${level})`
}

// The effort of the main loop's requests to the model, as the engine sends it: written when it changes.
async function noteEffort($: EngineInterface, level: string | number | undefined): Promise<void> {
  const now = level === undefined ? '' : String(level)
  if (now === lastEffort) {
    return
  }
  lastEffort = now
  try {
    await update($, effort, () => now)
  } catch (err) {
    $.ui.log(`team: effort: ${String(err)}`)
  }
}

// The tech lead's model for the summary, read at each refresh: the user may switch it with /model.
async function noteModel($: EngineInterface): Promise<void> {
  try {
    const now = await $.session.model()
    if (now !== (await read($, model))) {
      await update($, model, () => now)
    }
  } catch (err) {
    $.ui.log(`team: model: ${String(err)}`)
  }
}

// a newer than b, both "x.y.z".
function isNewer(a: string, b: string): boolean {
  const x = a.split('.').map(Number)
  const y = b.split('.').map(Number)
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    const d = (x[i] ?? 0) - (y[i] ?? 0)
    if (d !== 0) {
      return d > 0
    }
  }
  return false
}

// A tech lead looks, every 30 minutes, at the version published on the plugin's repository (its manifest on
// the default branch, read from raw.githubusercontent.com: no GitHub API call, nothing from the account's
// allowance). Newer than the one running, it goes on the board's foot, with a toast the first time.
async function checkLatest($: EngineInterface, nowMs: number): Promise<void> {
  if (updateCheckedAt !== 0 && nowMs - updateCheckedAt < UPDATE_CHECK_MS) {
    return
  }
  updateCheckedAt = nowMs
  try {
    const manifest = JSON.parse(await $.fs.read(`${$.plugin.root}/.claude-plugin/plugin.json`)) as { repository?: string }
    const repo = (manifest.repository ?? '').replace(/^https?:\/\/github\.com\//, '').replace(/\.git$/, '')
    if (repo === '') {
      return
    }
    const answer = await $.http.fetch(`https://raw.githubusercontent.com/${repo}/HEAD/.claude-plugin/plugin.json`)
    if (!answer.ok) {
      return
    }
    const published = (JSON.parse(answer.text) as { version?: string }).version ?? ''
    const running = await versionOf($)
    const newer = published !== '' && running !== '' && isNewer(published, running) ? published : ''
    if (newer !== '' && newer !== (await read($, latest))) {
      $.ui.toast(`team ${newer} is out: click update at the foot of the board`)
    }
    await update($, latest, () => newer)
  } catch (err) {
    $.ui.log(`team: update check: ${String(err)}`)
  }
}

// A click on update at the board's foot: /team:update, detached (team update start). It updates the
// plugin on every account of this machine and restarts the daemon on the new version when it runs, then
// waits for every live team session to reload it (reloadIfBehind).
async function startUpdate($: EngineInterface): Promise<void> {
  if (isStartingUpdate) {
    return
  }
  isStartingUpdate = true
  try {
    const cwd = (await readText($, `${await folderOf($)}/cwd`)) || (await $.session.cwd())
    const ran = await $.process.run(['team', 'update', 'start'], { cwd, timeoutMs: UPDATE_START_MS })
    $.ui.toast((ran.exitCode === 0 ? ran.stdout : ran.stderr || ran.stdout).trim() || 'update: no answer')
  } catch (err) {
    $.ui.log(`team: update: ${String(err)}`)
    $.ui.toast('the update did not start: run /team:update')
  } finally {
    isStartingUpdate = false
  }
}

// The plugin's version, read once from its manifest (at session start), for the foot of the board and the
// session's `version`.
let pluginVersion: string | undefined
async function versionOf($: EngineInterface): Promise<string> {
  if (pluginVersion === undefined) {
    try {
      const manifest = JSON.parse(await $.fs.read(`${$.plugin.root}/.claude-plugin/plugin.json`)) as { version?: string }
      pluginVersion = manifest.version ?? ''
    } catch {
      pluginVersion = ''
    }
  }
  return pluginVersion
}

// The folder this module wrote its `version` in; another one (none yet) gets it at the next chance.
let versionFolder = ''
// Writes the version the session loaded in a team session's folder, once: team update reads it.
async function noteVersion($: EngineInterface, folder: string): Promise<void> {
  if (versionFolder === folder) {
    return
  }
  try {
    const version = await versionOf($)
    if (version !== '') {
      await writeText($, `${folder}/version`, `${version}\n`)
    }
    versionFolder = folder
  } catch (err) {
    $.ui.log(`team: version: ${String(err)}`)
  }
}

// The newest version of the plugin installed on the session's account, as team update reads it
// (state.NewestPlugin): the newest of the version folders in <config>/plugins/cache/team/team, <config> the
// folder the session's `config` names (empty: ~/.claude). A folder
// marked `.orphaned_at` is not installed: Claude Code marks the previous version's folder so when it updates or
// uninstalls the plugin, and removes it 14 days later. Null when none is.
async function installedOf($: EngineInterface, folder: string): Promise<{ version: string } | null> {
  const config = (await readText($, `${folder}/config`)) || `${(await $.env.get('HOME')) ?? ''}/.claude`
  const cache = `${config}/plugins/cache/team/team`
  try {
    const versions = (await $.fs.list(cache)).filter(entry => entry.kind !== 'file' && /^\d+(\.\d+)*$/.test(entry.name)).map(entry => entry.name)
    // Newest first, so the mark is looked for only until the first folder without it.
    versions.sort((a, b) => (isNewer(a, b) ? -1 : isNewer(b, a) ? 1 : 0))
    for (const version of versions) {
      if (!(await $.fs.exists(`${cache}/${version}/.orphaned_at`))) {
        return { version }
      }
    }
  } catch {
    return null
  }
  return null
}

// The version this module reloaded the session to, or fell back to a restart for: once per version.
let reloadedTo = ''

// The from of the wake line team checkout-scheduler writes when the main checkout is free for the session.
const CHECKOUT = 'checkout'

// Whether the main checkout is free and this session still waits in its queue (team checkout-scheduler: the
// lock's first line names its holder, the queue holds one waiting session per line): only then is its "the main
// checkout is free" line delivered. With no repository known it cannot tell: the line is delivered.
async function waitsForCheckout($: EngineInterface, repo: string): Promise<boolean> {
  if (repo === '') {
    return true
  }
  const dir = `${await rootOf($)}/repos/${repo.replace('/', '_')}`
  if ((await readText($, `${dir}/checkout`)).split('\n')[0] !== '') {
    return false
  }
  return (await readText($, `${dir}/checkout.queue`)).split('\n').includes(await $.session.id())
}

// This session holds its repository's main checkout: the lock's first line is its id (team checkout-scheduler).
async function holdsCheckout($: EngineInterface, repo: string): Promise<boolean> {
  if (repo === '') {
    return false
  }
  const lock = await readText($, `${await rootOf($)}/repos/${repo.replace('/', '_')}/checkout`)
  return lock.split('\n')[0] === (await $.session.id())
}

// A newer version of the plugin installed on the session's account than the one it runs: the session reloads
// the plugin in place, once per version, with /reload-plugins (queued by the engine until the session is idle;
// --force, so a reload that drops the prompt cache is not skipped). A reload that works replaces this module
// and its call never resolves, so `reloading` names the version beforehand: the new version's module, finding
// its own version there, has the session read its role's rules again (reloadedPrompt). The call resolves only
// when the reload did not work (no `Reloaded:` line), or it rejects: then the session restarts instead, as the
// update restarts a session too old to reload (team update restart, detached), with `reloading` cleared,
// since the restart carries its own prompt. A session that holds its repository's main checkout (holdsCheckout)
// reloads only once it has given it back: it may be testing there, and a reload restarts the plugins' MCP
// servers, a browser's signed-in sessions with them. A done session neither reloads nor restarts: its work is
// over, and the dispatcher removes it. True when it started a reload.
async function reloadIfBehind($: EngineInterface, folder: string, status: Status): Promise<boolean> {
  const running = await versionOf($)
  if (running === '' || status.state === 'done') {
    return false
  }
  const installed = await installedOf($, folder)
  if (installed === null || installed.version === reloadedTo || !isNewer(installed.version, running)) {
    return false
  }
  if (await holdsCheckout($, status.repo ?? '')) {
    return false
  }
  reloadedTo = installed.version
  await writeText($, `${folder}/reloading`, `${installed.version}\n`)
  void reload($, folder)
  return true
}

async function reload($: EngineInterface, folder: string): Promise<void> {
  let text = ''
  try {
    text = ((await $.command.run({ command: 'reload-plugins', args: '--force' })).text ?? '').trim()
  } catch (err) {
    $.ui.log(`team: /reload-plugins: ${String(err)}`)
  }
  if (text.startsWith('Reloaded:')) {
    return
  }
  try {
    await writeText($, `${folder}/reloading`, '')
    const cwd = (await readText($, `${folder}/cwd`)) || (await $.session.cwd())
    const ran = await $.process.run(['team', 'update', 'restart', await $.session.id()], { cwd, timeoutMs: UPDATE_START_MS })
    if (ran.exitCode !== 0) {
      $.ui.log(`team: restart: ${(ran.stderr || ran.stdout).trim()}`)
    }
  } catch (err) {
    $.ui.log(`team: restart: ${String(err)}`)
  }
}

// What the session is told once it reloaded the plugin: today's restart prompt (team update) less what
// only a restart needs, since its background commands and subagents go on. An agent but the tech lead reads
// its brief again with the rules every brief shares, briefs/common.md, which its launch put in it.
function reloadedText(root: string, version: string, role: string): string {
  const lead = role === 'tech-lead'
  const told = lead ? `${root}/skills/tech-lead/SKILL.md` : `${root}/briefs/${role === 'review' ? 'reviewer' : role}.md and ${root}/briefs/common.md`
  const waiting =
    lead
      ? "If you were waiting for the user's answer, end your turn with that question again, whole, with its options, in its last line."
      : role === 'spike'
        ? 'Go on with your analysis.'
        : `If you are waiting for something (another agent, the checkout, CI), declare it with team status <waiting|working> "<what you wait for>" [--for <minutes>] and end your turn.`
  return `The team plugin was updated to ${version} and this session reloaded it in place. Your role's rules may have changed: read ${told} again now, whole, and follow ${lead ? 'it' : 'them'} from here on (${lead ? 'its' : 'their'} {{...}} placeholders stand for what you already know: your issue, branch, worktree, repository). Then go on from where you were. ${waiting}`
}

// The plugin's `team` for this version, installed as its SessionStart hook installs it (install.sh --if-needed),
// which a reload in place does not run. Empty when it is there, else the first line of the install's error.
async function installTeam($: EngineInterface): Promise<string> {
  try {
    const ran = await $.process.run(['sh', `${$.plugin.root}/install.sh`, '--if-needed'], { timeoutMs: INSTALL_MS })
    if (ran.exitCode === 0) {
      return ''
    }
    return firstLine(ran.stderr) || firstLine(ran.stdout) || `exit status ${ran.exitCode}`
  } catch (err) {
    return firstLine(String(err))
  }
}

function firstLine(text: string): string {
  return (text.trim().split('\n')[0] ?? '').trim()
}

// At session start, after a reload to this version (`reloading` names it, reloadIfBehind): the prompt that has
// the session read its role's rules again, once, submitted once the plugin's `team` is installed (installTeam),
// since every step of those rules is a `team` command; an install that failed opens the prompt with its error and
// how to install it. A session done meanwhile is told nothing: its work is over.
async function reloadedPrompt($: EngineInterface, folder: string, role: string): Promise<void> {
  try {
    const version = await versionOf($)
    if (version === '' || (await readText($, `${folder}/reloading`)) !== version) {
      return
    }
    await writeText($, `${folder}/reloading`, '')
    if ((await readStatus($, folder)).state === 'done') {
      return
    }
    const failed = await installTeam($)
    const opening = failed === '' ? '' : `team could not be installed: ${failed}. Run sh ${$.plugin.root}/install.sh before you follow the rules.\n`
    void submit($, opening + reloadedText($.plugin.root, version, role)).catch(err => $.ui.log(`team: ${String(err)}`))
  } catch (err) {
    $.ui.log(`team: reloaded: ${String(err)}`)
  }
}

async function openBoard($: EngineInterface): Promise<void> {
  await $.ui.open({ id: PANE, title: 'Team' })
}

async function openDev($: EngineInterface): Promise<void> {
  await $.ui.open({ id: DEV_PANE, title: 'Team' })
}


async function tick($: EngineInterface): Promise<void> {
  if (isSyncing) {
    return
  }
  isSyncing = true
  try {
    const folder = await folderOf($)
    const role = await readText($, `${folder}/role`)
    if (role === '') {
      return
    }
    await noteVersion($, folder)
    const nowMs = await $.clock.now()
    const now = Math.floor(nowMs / 1000)
    expected = expected.filter(x => x.until > nowMs)
    const tickNumber = ticks++
    let status = await readStatus($, folder)
    if (tickNumber % ALIVE_EVERY_TICKS === 0) {
      await writeText($, `${folder}/alive`, `${now}\n`)
      // An agent silent for 20 minutes while it should be working: stuck. Not a tech lead: waiting for the
      // user or the team is its normal state, and a dead one turns red through the dispatcher. Nor an agent whose
      // last stop left background work of its own in flight: it waits for that work, which wakes it.
      const idleSince = Number(await readText($, `${folder}/idle`))
      if (
        role !== 'tech-lead' &&
        !isBusyNow() &&
        status.state === 'working' &&
        idleSince > 0 &&
        now - idleSince > STUCK_AFTER_S &&
        (status.busy_until ?? 0) < now &&
        (await read($, background)) === 0
      ) {
        await setState($, folder, 'stuck', `silent for ${age(idleSince, now)} with nothing to wait for`)
        status = await readStatus($, folder)
      }
    }
    // A turn that ended on an error Claude Code has not recorded yet in the transcript: read again (readError).
    if (status.state === 'stuck' && status.detail === ERROR_UNREAD) {
      await readError($, folder)
      status = await readStatus($, folder)
    }
    if (role === 'tech-lead') {
      if (tickNumber % BOARD_EVERY_TICKS === 0 && status.repo) {
        await refreshBoard($, status.repo)
        await keepDispatcher($, status.repo, nowMs)
        await checkLatest($, nowMs)
        await noteModel($)
        if (!isPaneOpened) {
          isPaneOpened = true
          void openBoard($)
        }
      }
    }
    if (role === 'dev' && tickNumber % BOARD_EVERY_TICKS === 0) {
      // What the pane cannot read never keeps the session from its wakes and its color.
      try {
        await refreshDev($, folder, status, now)
        await noteModel($)
      } catch (err) {
        $.ui.log(`team: dev pane: ${String(err)}`)
      }
      if (!isPaneOpened) {
        isPaneOpened = true
        void openDev($)
      }
    }
    if (!isBusyNow()) {
      // An agent whose turn ended on the context limit is compacted first, then woken (compactContext): no reload
      // and no other wake before, since no prompt fits its conversation until then.
      const isCompactionDue = status.state === 'working' && status.detail === COMPACTING
      if (!isCompactionDue) {
        // A newer version installed on the account: the session reloads it, and these turns' work ends here:
        // the new version's module delivers the wakes and applies the name and the color, so nothing is marked
        // read by a module whose prompt never goes out. What fails there never keeps the session from its wakes
        // and its color.
        try {
          if (await reloadIfBehind($, folder, status)) {
            return
          }
        } catch (err) {
          $.ui.log(`team: reload: ${String(err)}`)
        }
        // A done session is never woken: its work is over and it is about to go, so the lines waiting in `wake`
        // are dropped. The usage limit's wake goes alone: what else waits reaches the turn it starts as a note.
        if (status.state === 'done') {
          await dropWakes($, folder)
        } else if (!(await limitWake($, folder, now))) {
          await wakeUp($, folder, role, status, now)
        }
      }
      await apply($, 'name', 'rename', await readText($, `${folder}/name`), nowMs)
      await apply($, 'color', 'color', COLORS[status.state ?? ''] ?? '', nowMs)
      // The compaction waits, as a wake does, until the turn has been over for a few seconds, and for no turn that
      // started meanwhile.
      const idleSince = Number(await readText($, `${folder}/idle`))
      if (isCompactionDue && idleSince > 0 && now - idleSince >= WAKE_QUIET_S && !isBusyNow()) {
        void compactContext($, folder)
      }
    } else if (role === 'tech-lead' || status.state !== 'done') {
      // In a turn, a session reads what is written to it at its next request, as a note: a tech lead what the
      // agents write, any other session the user's comments too. So does one whose wake's prompt is still on its
      // way to its turn (entering): that turn's first request carries the note with the prompt. A done one,
      // nothing: its lines are dropped.
      try {
        await carryInTurn($, folder, role, status)
      } catch (err) {
        $.ui.log(`team: note: ${String(err)}`)
      }
    }
  } catch (err) {
    $.ui.log(`team: ${String(err)}`)
  } finally {
    isSyncing = false
  }
}

// A wake line as team dispatch and team checkout-scheduler write it: time, from, what, link, then its kind when it
// has one. A GitHub comment's from is "<author> on #<issue>", the issue being its thread (an issue and the pull
// requests that close it), its time is the comment's and its link the comment's own; its kind is `fyi` when it asks
// no answer (team comment --fyi), `note` when it is written to nobody (team note).
type WakeLine = { time: number; from: string; link: string; text: string; kind: string }

// What the session wrote on GitHub (team comment, team note), one line of `commented` each: when, on which
// thread, to whom (an address; empty for a note).
type Said = { time: number; issue: string; to: string }

// The author of the comments written on GitHub without a header (team dispatch): the user.
const USER = 'the user'

// "<author> on #<issue>" as its author and its issue; null for a line that is not a GitHub comment.
function commentOf(from: string): { author: string; issue: string } | null {
  const match = /^(.+) on #(\d+)$/.exec(from)
  return match === null ? null : { author: match[1] ?? '', issue: match[2] ?? '' }
}

async function saidOf($: EngineInterface, folder: string): Promise<Said[]> {
  return (await readText($, `${folder}/commented`))
    .split('\n')
    .filter(line => line !== '')
    .map(line => {
      const [time = '', issue = '', to = ''] = line.split('\t')
      return { time: Number(time), issue, to }
    })
}

// When each comment first reached this repository's tech lead, by link: delivered in a wake (wakeUp) or listed
// by team mentions, one line of the repository's `seen` each, <time> <link>. Shared by the successive
// tech lead sessions of the repository on this machine; only ever appended to.
type Seen = Map<string, number>

async function seenFile($: EngineInterface, repo: string): Promise<string> {
  return `${await rootOf($)}/repos/${repo.replace('/', '_')}/seen`
}

async function seenOf($: EngineInterface, repo: string): Promise<Seen> {
  const seen: Seen = new Map()
  for (const line of (await readText($, await seenFile($, repo))).split('\n')) {
    const [time = '', link = ''] = line.split('\t')
    if (link !== '' && Number(time) > 0 && !seen.has(link)) {
      seen.set(link, Number(time))
    }
  }
  return seen
}

// Appends the links that reached the tech lead now to the repository's `seen`. A file that exists but cannot
// be read is left as it is: written whole, it would lose what it held.
async function noteSeen($: EngineInterface, repo: string, links: string[]): Promise<void> {
  const file = await seenFile($, repo)
  const now = Math.floor((await $.clock.now()) / 1000)
  let before = (await $.fs.exists(file)) ? await $.fs.read(file) : ''
  if (before !== '' && !before.endsWith('\n')) {
    before += '\n'
  }
  await writeText($, file, `${before}${links.map(link => `${now}\t${link}\n`).join('')}`)
}

// A comment the session already answered. In a tech lead: one of the user's by any later comment of the
// session on its thread; an agent's only by a comment of the session written to that agent on its thread
// after the comment reached the tech lead (`seen`), so one never seen is never answered. In any other
// session: never the tech lead's, which is always delivered (a deleted one aside, isGone); anyone else's by
// any later comment of the session on its thread, a note included, whoever it was to.
function isAnswered(line: WakeLine, said: Said[], role: string, seen: Seen): boolean {
  const comment = commentOf(line.from)
  if (comment === null || !(line.time > 0)) {
    return false
  }
  if (role !== 'tech-lead' && comment.author === 'tech lead') {
    return false
  }
  if (role === 'tech-lead' && comment.author !== USER) {
    const at = seen.get(line.link)
    return at !== undefined && said.some(s => s.issue === comment.issue && s.to === comment.author && s.time > at)
  }
  return said.some(s => s.issue === comment.issue && s.time > line.time)
}

// A question the session asked on GitHub (team comment without --fyi, or one left in its chat that team dispatch
// posted), one line of `questions` each: when, on which thread, whom, the comment's link, its first line. A tech
// lead has none.
type Question = { time: number; issue: string; to: string; link: string; text: string }

// The session's questions no comment written to it answers yet, in the order asked, as team mentions and the `team`
// commands tell it (internal/cli/questions.go): a later comment of the one asked, on the same thread, answers
// one; a note does not, nor an --fyi that crossed it, written less than CROSSING_S after it by someone the plugin
// had not shown it yet. What it showed the tech lead (`seen`) is known on the tech lead's machine only: anywhere
// else a question counts as not shown.
async function openOf($: EngineInterface, folder: string): Promise<Question[]> {
  const asked = (await readText($, `${folder}/questions`))
    .split('\n')
    .filter(line => line !== '')
    .map((line): Question => {
      const [time = '', issue = '', to = '', link = '', text = ''] = line.split('\t')
      return { time: Number(time), issue, to, link, text }
    })
  if (asked.length === 0) {
    return []
  }
  const lines = await linesOf($, folder)
  const { repo } = await readStatus($, folder)
  const seen: Seen = repo === undefined ? new Map() : await seenOf($, repo)
  return asked.filter(
    question =>
      !lines.some(line => {
        const comment = commentOf(line.from)
        if (comment === null || comment.author !== question.to || comment.issue !== question.issue || line.kind === 'note' || !(line.time > question.time)) {
          return false
        }
        const isShown = (seen.get(question.link) ?? Infinity) < line.time
        return line.kind !== 'fyi' || line.time - question.time >= CROSSING_S || isShown
      }),
  )
}

// A GitHub comment's link as team dispatch writes it (the comment's html_url) as its repository and its id;
// null for any other link (a new issue) or none (the checkout).
function commentLink(link: string): { repo: string; id: string } | null {
  const match = /^https:\/\/[^/]+\/([^/]+)\/([^/]+)\/(?:issues|pull)\/\d+#issuecomment-(\d+)$/.exec(link)
  return match === null ? null : { repo: `${match[1] ?? ''}/${match[2] ?? ''}`, id: match[3] ?? '' }
}

// The comments GitHub no longer has, by link: never asked about again in this session.
const gone = new Set<string>()

// A comment deleted since it was written: GitHub answers 404 for it. Any other failure (no network, the
// hourly allowance) tells nothing, and keeps it.
async function isGone($: EngineInterface, cwd: string, link: string): Promise<boolean> {
  const comment = commentLink(link)
  if (comment === null) {
    return false
  }
  try {
    const ran = await $.process.run(['gh', 'api', `repos/${comment.repo}/issues/comments/${comment.id}`, '--silent'], { cwd, timeoutMs: GITHUB_TIMEOUT_MS })
    if (ran.exitCode !== 0 && /HTTP 404/.test(ran.stderr)) {
      gone.add(link)
      return true
    }
  } catch (err) {
    $.ui.log(`team: comment lookup: ${String(err)}`)
  }
  return false
}

// The lines of the session's `wake`.
async function linesOf($: EngineInterface, folder: string): Promise<WakeLine[]> {
  let wake = ''
  try {
    wake = await $.fs.read(`${folder}/wake`)
  } catch {
    wake = ''
  }
  return wake
    .split('\n')
    .filter(line => line !== '')
    .map(line => {
      const [time = '', from = '', what = '', link = '', kind = ''] = line.split('\t')
      return { time: Number(time), from, link, text: `${from}: ${what}${link !== '' ? ` (${link})` : ''}`, kind }
    })
}

// Those lines no wake has read yet (`wake-read` counts those it read), and how many lines `wake` holds.
async function unreadOf($: EngineInterface, folder: string): Promise<{ count: number; unread: WakeLine[] }> {
  const lines = await linesOf($, folder)
  let delivered = Number(await readText($, `${folder}/wake-read`)) || 0
  if (delivered > lines.length) {
    delivered = 0
  }
  return { count: lines.length, unread: lines.slice(delivered) }
}

// A done session's lines in `wake` no wake has read: marked read (`wake-read`), never delivered.
async function dropWakes($: EngineInterface, folder: string): Promise<void> {
  const { count, unread } = await unreadOf($, folder)
  if (unread.length > 0) {
    await writeText($, `${folder}/wake-read`, `${count}\n`)
  }
}

// Those lines' comments a wake checks again as it delivers them, asking GitHub: without the ones deleted since
// (isGone).
async function withoutDeleted($: EngineInterface, folder: string, lines: WakeLine[]): Promise<WakeLine[]> {
  if (!lines.some(line => commentLink(line.link) !== null)) {
    return lines
  }
  const cwd = (await readText($, `${folder}/cwd`)) || (await $.session.cwd())
  const deleted = await Promise.all(lines.map(line => isGone($, cwd, line.link)))
  return lines.filter((_, i) => !deleted[i])
}

// A comment in a session's `wake`, carried in a note, by link: from whom (a wake line's from), when the main
// loop's request that carried it started, 0 while it waits for one, and when it was written (a wake line's
// time, 0 when unknown), which decides whether it ends a wait as a wake would (answered). One line of the
// session's `carried` each, <at> <from> <link> <time>, until a wake has read every line of `wake` up to it.
type Carried = { at: number; from: string; link: string; time: number }

async function carriedOf($: EngineInterface, folder: string): Promise<Carried[]> {
  return (await readText($, `${folder}/carried`))
    .split('\n')
    .filter(line => line !== '')
    .map(line => {
      const [at = '', from = '', link = '', time = ''] = line.split('\t')
      return { at: Number(at) || 0, from, link, time: Number(time) || 0 }
    })
    .filter(note => note.link !== '')
}

async function writeCarried($: EngineInterface, folder: string, notes: Carried[]): Promise<void> {
  await writeText($, `${folder}/carried`, notes.map(note => `${note.at}\t${note.from}\t${note.link}\t${note.time}\n`).join(''))
}

// `carried` is written between turns and at a request of the turn: one write after the other.
let carriedLock: Promise<void> = Promise.resolve()
function withCarried(work: () => Promise<void>): Promise<void> {
  const run = carriedLock.then(work)
  carriedLock = run.catch(() => undefined)
  return run
}

// The notes appended and not carried by a request yet, in the order appended (read again from `carried` when a
// reload starts the module: readCarried): the next request of the main loop carries them (carriedNow).
let pending: Carried[] = []
// The links whose note the engine refused, or failed to append: a wake delivers them, as before notes.
const refused = new Set<string>()

// A GitHub comment whose note the engine did not refuse: in a tech lead, an agent's (a developer, a reviewer, a
// QA agent, a spike, another repository's tech lead), not the user's; in any other session, anyone's.
function isCarriable(line: WakeLine, role: string): boolean {
  const comment = commentOf(line.from)
  return comment !== null && (role !== 'tech-lead' || comment.author !== USER) && line.link !== '' && !refused.has(line.link)
}

// Appends lines a wake has checked (isAnswered, isGone) to the session's conversation as one note, which the
// model reads at the next request of its main loop, its next turn's first when none runs: who wrote, on which
// issue, the first line and the link, as a wake says them. They wait in `carried` for that request.
async function carry($: EngineInterface, folder: string, role: string, lines: WakeLine[]): Promise<void> {
  const fresh = lines.filter(line => isCarriable(line, role))
  if (fresh.length === 0) {
    return
  }
  await withCarried(async () => {
    const notes = await carriedOf($, folder)
    const known = new Set(notes.map(note => note.link))
    const lines = fresh.filter(line => !known.has(line.link))
    if (lines.length === 0) {
      return
    }
    const added = lines.map(line => ({ at: 0, from: line.from, link: line.link, time: line.time > 0 ? line.time : 0 }))
    const text = `for you on GitHub: ${lines.map(line => line.text).join('; ')}`
    let reason: string | undefined
    try {
      reason = (await $.session.append({ message: { type: 'user', content: [{ type: 'text', text }] } })).deny
    } catch (err) {
      reason = String(err)
    }
    if (reason !== undefined) {
      $.ui.log(`team: note: ${reason}`)
      for (const note of added) {
        refused.add(note.link)
      }
      return
    }
    // Accepted: the next request of the main loop carries it, so it waits for one from now.
    pending.push(...added)
    await writeCarried($, folder, [...notes, ...added])
  })
}

// A session busy in a turn: the lines that arrived, not carried yet, that it may carry (isCarriable) are checked
// as a wake checks them and appended as a note.
async function carryInTurn($: EngineInterface, folder: string, role: string, status: Status): Promise<void> {
  const isTechLead = role === 'tech-lead'
  const repo = status.repo ?? ''
  const { unread } = await unreadOf($, folder)
  let lines = unread.filter(line => isCarriable(line, role) && !gone.has(line.link))
  if ((isTechLead && repo === '') || lines.length === 0) {
    return
  }
  const known = new Set((await carriedOf($, folder)).map(note => note.link))
  lines = lines.filter(line => !known.has(line.link))
  if (lines.length === 0) {
    return
  }
  const said = await saidOf($, folder)
  const seen = isTechLead ? await seenOf($, repo) : new Map<string, number>()
  lines = lines.filter(line => !isAnswered(line, said, role, seen))
  if (lines.length > 0) {
    await carry($, folder, role, await withoutDeleted($, folder, lines))
  }
}

// A request of the main loop carried the notes appended before it started: their lines have reached the session
// now, in a tech lead recorded in the repository's `seen`, and a line from the one it waits on ends that wait
// (answered).
async function carriedNow($: EngineInterface, notes: Carried[]): Promise<void> {
  const folder = await folderOf($)
  const now = Math.floor((await $.clock.now()) / 1000)
  const links = new Set(notes.map(note => note.link))
  await withCarried(async () => {
    const all = await carriedOf($, folder)
    await writeCarried($, folder, all.map(note => (note.at === 0 && links.has(note.link) ? { ...note, at: now } : note)))
  })
  const role = await readText($, `${folder}/role`)
  const status = await readStatus($, folder)
  if (role === 'tech-lead' && status.repo) {
    await noteSeen($, status.repo, [...links])
  }
  await answered($, folder, role, notes, now)
}

// A wake read every line of `wake`: the notes of the lines it read itself are dropped, as are those a request
// carried. A note that waits for its request stays.
async function dropCarried($: EngineInterface, folder: string, read: WakeLine[]): Promise<void> {
  const links = new Set(read.map(line => line.link))
  pending = pending.filter(note => !links.has(note.link))
  await withCarried(async () => {
    const all = await carriedOf($, folder)
    await writeCarried($, folder, all.filter(note => note.at === 0 && !links.has(note.link)))
  })
}

// Whether the module already started in this process (a reload), recording that it has. A state that cannot be
// read counts as a new process: a wake then delivers the waiting notes' comments, so none is lost.
async function wasLoaded($: EngineInterface): Promise<boolean> {
  try {
    if (await read($, loaded)) {
      return true
    }
    await update($, loaded, () => true)
  } catch (err) {
    $.ui.log(`team: loaded: ${String(err)}`)
  }
  return false
}

// At session start, the notes still waiting in `carried` for their request. After a reload, in the same
// process, they wait there still: the next request of the main loop carries them. In a new process (a restart, a
// resume) they went with the old one: read back as not carried, so a wake delivers their comments and no request
// marks them carried or `seen`.
async function readCarried($: EngineInterface, folder: string, isReload: boolean): Promise<void> {
  await withCarried(async () => {
    const notes = await carriedOf($, folder)
    if (isReload) {
      pending = notes.filter(note => note.at === 0)
      return
    }
    pending = []
    if (notes.some(note => note.at === 0)) {
      await writeCarried($, folder, notes.filter(note => note.at !== 0))
    }
  })
}

// Wakes the session, between turns, with what was written to it since: a GitHub comment the dispatcher
// appended to `wake` (one line each: time, from, what, link), the main checkout freed for it (only while it is
// still free and the session still waits in its queue, waitsForCheckout), and for a tech lead the messages other
// repositories left in its inbox. Once the model has been stopped a few seconds; a
// tech lead whose last message asked the user something in its chat holds for the user, who is talking to
// it, until the user writes to it on GitHub: that is the user talking too, and every fresh line goes with it.
// While it holds, the agents' comments go into its conversation as a note (carry); the rest waits.
// Each comment is checked again as it is delivered: one the session already answered on GitHub (isAnswered),
// then, asking GitHub, one deleted since (isGone), is delivered without a turn; with nothing left, no wake.
// A comment a note carries is not delivered again: one a request carried, and in a tech lead holding for the
// user one still waiting for its request, which its next turn carries; otherwise that one is delivered too.
// `wake-read`, beside it, counts the lines delivered, so a restart does not deliver them again. A line from
// the one the session waits on ends that wait before the turn starts (answered). In a tech lead, the links
// delivered go to the repository's `seen` once the prompt entered (noteSeen). Until the turn of its prompt
// starts, the session counts as busy (submit): what lands meanwhile goes into that turn as a note, never in a
// second wake queued behind it.
async function wakeUp($: EngineInterface, folder: string, role: string, status: Status, now: number): Promise<void> {
  const idleSince = Number(await readText($, `${folder}/idle`))
  if (!(idleSince > 0) || now - idleSince < WAKE_QUIET_S) {
    return
  }
  const isInChat = role === 'tech-lead' && status.state === 'you' && (status.asked_on ?? null) === null
  const parts: string[] = []
  const { count, unread: arrived } = await unreadOf($, folder)
  const notes = arrived.length > 0 ? await carriedOf($, folder) : []
  const noted = new Map(notes.map(note => [note.link, note.at]))
  const fresh = arrived.filter(line => {
    const at = noted.get(line.link)
    return at === undefined || (at === 0 && !isInChat)
  })
  const said = fresh.length > 0 ? await saidOf($, folder) : []
  const repo = role === 'tech-lead' ? (status.repo ?? '') : ''
  const seen = fresh.length > 0 && repo !== '' ? await seenOf($, repo) : new Map<string, number>()
  // The main checkout freed for the session, only while it is still free and the session still waits for it:
  // once it holds it, someone else took it, or it left the queue, the line is dropped, read with the rest.
  const isCheckoutFree = fresh.some(line => line.from === CHECKOUT) ? await waitsForCheckout($, status.repo ?? '') : true
  // First what needs no call to GitHub: the comments answered, and those already found deleted.
  let kept = fresh.filter(line => (line.from !== CHECKOUT || isCheckoutFree) && !isAnswered(line, said, role, seen) && !gone.has(line.link))
  const isHolding = () => isInChat && !kept.some(line => commentOf(line.from)?.author === USER)
  if (isHolding()) {
    const agents = kept.filter(line => isCarriable(line, role))
    if (repo !== '' && agents.length > 0) {
      await carry($, folder, role, await withoutDeleted($, folder, agents))
    }
    return
  }
  if (kept.some(line => commentLink(line.link) !== null)) {
    kept = await withoutDeleted($, folder, kept)
    // A turn that started while GitHub answered (the user wrote) has the wake wait for its end, checked again.
    if (isBusyNow()) {
      return
    }
    if (isHolding()) {
      if (repo !== '') {
        await carry($, folder, role, kept)
      }
      return
    }
  }
  if (arrived.length > 0) {
    await writeText($, `${folder}/wake-read`, `${count}\n`)
    if (notes.length > 0) {
      await dropCarried($, folder, fresh)
    }
  }
  if (kept.length > 0) {
    parts.push(`for you on GitHub: ${kept.map(line => line.text).join('; ')}`)
    await answered($, folder, role, kept, now)
  }
  if (role === 'tech-lead' && status.repo) {
    const inbox = await inboxOf($, status.repo)
    const unread = inbox.filter(name => !toldInbox.has(name))
    if (unread.length > 0) {
      parts.push(`${unread.length} message(s) from other repositories: team inbox read`)
    }
    toldInbox = new Set(inbox)
  }
  if (parts.length > 0) {
    // In a tech lead, what the prompt carried has reached it once the prompt entered: `seen`.
    const links = repo !== '' ? kept.map(line => line.link).filter(link => link !== '') : []
    void submit($, parts.join('; '))
      .then(async result => {
        if (result.drop === undefined && links.length > 0) {
          await noteSeen($, repo, links)
        }
      })
      .catch(err => $.ui.log(`team: ${String(err)}`))
  }
}

// A comment from the one the session waits on (`waits_on`, recorded by team comment) ends the wait: working,
// answered by them, with nothing to put back, so markTurn does not restore the wait when the turn it wakes
// ends. A tech lead that asked the user in its own chat waits on the user, who may answer on GitHub too: as a
// prompt the user types, the user's comment ends that wait. A comment from anyone else leaves the wait: worked
// for the turn, back to waiting after it. So does one of the tech lead's written before the question (the wait's
// `since`), which is always delivered, late too, and any that leaves an agent's question to its author open
// (openOf), as an --fyi that crossed it. While markTurn keeps a wait for the turn's end (`resume_to`: the one it
// was woken in, or one team comment recorded in the turn), that is the wait. Each `from` is a wake line's as team
// dispatch writes it, "<author> on #<issue>". A done session waits on nobody, whatever team comment recorded after
// team done: it stays done.
async function answered($: EngineInterface, folder: string, role: string, lines: { from: string; time?: number }[], now: number): Promise<void> {
  const open = await openOf($, folder)
  const status = await readStatus($, folder)
  const wait = status.state !== 'done' && status.resume_to !== undefined ? status.resume_to : status
  const isTechLeadAsking = wait.state === 'you' && role === 'tech-lead'
  const isInChat = isTechLeadAsking && (status.asked_on ?? null) === null
  const isWaiting = wait.state === 'others' || (isTechLeadAsking && !isInChat)
  const waitsOn = isInChat ? USER : isWaiting ? status.waits_on : undefined
  if (waitsOn === undefined) {
    return
  }
  const since = wait.since ?? 0
  const author = lines
    .filter(line => commentOf(line.from)?.author !== 'tech lead' || (line.time ?? 0) > since)
    .map(line => commentOf(line.from)?.author)
    .find(from => from === waitsOn)
  if (author === undefined || open.some(question => question.to === author)) {
    return
  }
  status.state = 'working'
  status.detail = `answered by ${author}`
  status.since = now
  delete status.waits_on
  delete status.resume_to
  await writeText($, `${folder}/status`, `${JSON.stringify(status)}\n`)
}

// The user writing to a team session (at its prompt, through Remote Control or Slack): it works with them,
// and whatever it waited on is over (markTurn would otherwise put the wait back when the turn ends). A tech
// lead the user comes back to after a pause hears, in one line of context, that other repositories left
// messages in its inbox; the messages never enter the conversation here. The plugin's own wakes, the
// engine's notifications and the `team` commands' prompts are not the user. A done session stays done.
async function heardUser($: EngineInterface): Promise<string | undefined> {
  const folder = await folderOf($)
  const role = await readText($, `${folder}/role`)
  if (role === '') {
    return undefined
  }
  const now = Math.floor((await $.clock.now()) / 1000)
  const status = await readStatus($, folder)
  if (status.state === 'done') {
    return undefined
  }
  if (status.state !== 'working' || status.detail !== 'with you') {
    status.since = now
  }
  status.state = 'working'
  status.detail = 'with you'
  delete status.resume_to
  await writeText($, `${folder}/status`, `${JSON.stringify(status)}\n`)
  if (role !== 'tech-lead' || !status.repo) {
    return undefined
  }
  const before = Number(await readText($, `${folder}/last-prompt`)) || 0
  await writeText($, `${folder}/last-prompt`, `${now}\n`)
  if (now - before < INBOX_PAUSE_S) {
    return undefined
  }
  const waiting = (await inboxOf($, status.repo)).length
  return waiting === 0 ? undefined : `📨 ${waiting} message(s) from other repositories wait in your inbox (team inbox). Mention it in one line before answering, do not read them unless the user wants to; answer what the user asked.`
}

// A turn of the main loop that ended on an API error: the session may be stopped on the usage limit, alive and
// waiting for it to reset. The turn's end says `error` alone, not which one; the StopFailure that names it never
// reaches the module on an account whose organization seats Claude Code's built-in sec-default, which runs first
// and does not pass it on. `limited`, in its folder, holds when it stopped and, once found, beside it the reset
// its wake waits for (limitWake), until the wake or the next turn that starts.
async function stoppedOnError($: EngineInterface): Promise<void> {
  const folder = await folderOf($)
  if ((await readText($, `${folder}/role`)) === '') {
    return
  }
  await writeText($, `${folder}/limited`, `${Math.floor((await $.clock.now()) / 1000)}\n`)
}

// At the stop of a turn of an agent (a developer, reviewer, QA agent or spike), the background work Claude Code
// says is in flight (the Stop hook's `background_tasks`), running or pending, recorded in `background`: while any
// is, the agent waits on its own work, which wakes it, and its silence is no sign it is stuck (tick).
async function noteBackground($: EngineInterface, tasks: readonly { status: string }[]): Promise<void> {
  const role = await readText($, `${await folderOf($)}/role`)
  if (role === '' || role === 'tech-lead') {
    return
  }
  const inFlight = tasks.filter(task => task.status === 'running' || task.status === 'pending').length
  await update($, background, () => inFlight)
}

// "2026-11-26T19:09:59.873694+01:00", as clessidra writes a time, in seconds: its fraction cut to milliseconds,
// as every JavaScript engine reads it. NaN when it is no time.
function secondsOf(time: string): number {
  return Math.floor(Date.parse(time.replace(/(\.\d{3})\d+/, '$1')) / 1000)
}

// When the usage limit a session stopped on (at `stop`) resets: the plan usage the dispatcher reads for the
// board (team dispatch, `clessidra --json`, one file per Claude Code config folder), the reset of the
// window at its limit, the later one when both are. With no window at its limit (read before the stop, after a
// reset that came between the stop and the read, or a stop on another API error), the 5-hour window's reset,
// never the weekly one's: a needless wake costs one turn, a session left stopped for days costs the work. Null
// when none is known yet: no file, or a reset not after the stop (a file read before the window started).
async function resetOf($: EngineInterface, stop: number): Promise<number | null> {
  const config = (await $.env.get('CLAUDE_CONFIG_DIR')) || `${(await $.env.get('HOME')) ?? ''}/.claude`
  let windows: { window?: string; outcome?: string; resets_at?: string | null }[] = []
  try {
    const usage = JSON.parse(await $.fs.read(`${await rootOf($)}/usage/${config.replace(/\//g, '_')}.json`)) as { windows?: typeof windows }
    windows = usage.windows ?? []
  } catch {
    return null
  }
  const known = windows
    .map(w => ({ window: w.window, isAtLimit: w.outcome === 'limit_reached', reset: secondsOf(w.resets_at ?? '') }))
    .filter(w => Number.isFinite(w.reset))
  const [latest] = known.filter(w => w.isAtLimit).sort((a, b) => b.reset - a.reset)
  const chosen = latest ?? known.find(w => w.window === '5h')
  return chosen !== undefined && chosen.reset > stop ? chosen.reset : null
}

// Wakes a session stopped on the usage limit once the limit has reset, once per stop: true when it did. The
// reset is the first one resetOf finds after the stop, kept in `limited` beside the stop, "<stop>\t<reset>":
// a later read of the plan usage no longer moves it, as one that shows another account signed in on the same
// config folder, or the account's next window, would, later or to none. While none is found, the session is
// woken 5 hours after the stop.
async function limitWake($: EngineInterface, folder: string, now: number): Promise<boolean> {
  const [stopText = '', keptText = ''] = (await readText($, `${folder}/limited`)).split('\t')
  const stop = Number(stopText)
  const idleSince = Number(await readText($, `${folder}/idle`))
  if (!(stop > 0) || !(idleSince > 0)) {
    return false
  }
  let reset = Number(keptText)
  if (!(reset > 0)) {
    const found = await resetOf($, stop)
    if (found !== null) {
      reset = found
      await writeText($, `${folder}/limited`, `${stop}\t${found}\n`)
    }
  }
  if (now < (reset > 0 ? reset : stop + LIMIT_LONGEST_S)) {
    return false
  }
  await writeText($, `${folder}/limited`, '')
  void submit($, LIMIT_WAKE).catch(err => $.ui.log(`team: ${String(err)}`))
  return true
}

async function failedTurn($: EngineInterface, reason: string): Promise<void> {
  const folder = await folderOf($)
  if ((await readText($, `${folder}/role`)) === '') {
    return
  }
  if (reason === 'refusal') {
    await setState($, folder, 'stuck', 'the model refused')
    return
  }
  await setState($, folder, 'stuck', ERROR_UNREAD)
  await readError($, folder)
}

// An entry of the session's transcript, as Claude Code writes it, one JSON object per line: what is read of it.
type TranscriptEntry = {
  type?: string
  timestamp?: string
  isApiErrorMessage?: boolean
  error?: string
  customTitle?: string
  message?: { role?: string; content?: unknown }
}

// The entries of a part of the session's transcript, its first bytes or its last ones (`atEnd`), in the order
// written: the lines there that are whole JSON objects. None when the session keeps no transcript here or it
// cannot be read.
async function transcriptPart($: EngineInterface, atEnd: boolean): Promise<TranscriptEntry[]> {
  try {
    const { transcriptPath } = await $.session.info()
    if (transcriptPath === '') {
      return []
    }
    const { size } = await $.fs.stat(transcriptPath)
    const offset = atEnd ? Math.max(0, size - TRANSCRIPT_PART_BYTES) : 0
    const text = await $.fs.read(transcriptPath, { offset, length: Math.min(TRANSCRIPT_PART_BYTES, size - offset) })
    const entries: TranscriptEntry[] = []
    for (const line of text.split('\n')) {
      try {
        const entry: unknown = JSON.parse(line)
        if (typeof entry === 'object' && entry !== null && !Array.isArray(entry)) {
          entries.push(entry as TranscriptEntry)
        }
      } catch {
        // A line the part cuts, or an empty one.
      }
    }
    return entries
  } catch {
    return []
  }
}

// The text of a transcript entry's message: its content when that is a text, else its text blocks joined.
function textOf(entry: TranscriptEntry): string {
  const content = entry.message?.content
  if (typeof content === 'string') {
    return content
  }
  if (!Array.isArray(content)) {
    return ''
  }
  return content
    .map((block: unknown) => {
      const { type, text } = (typeof block === 'object' && block !== null ? block : {}) as { type?: unknown; text?: unknown }
      return type === 'text' && typeof text === 'string' ? text : ''
    })
    .join('')
}

// Tells apart the error a turn ended on (ERROR_UNREAD) from Claude Code's own record of it, the last assistant
// entry of the transcript: an API error (`isApiErrorMessage`) stamped within ERROR_ENTRY_S of the failure (the
// stuck state's since) is the failure's, `rate_limit` the usage limit, `invalid_request` on "Prompt is too long"
// the context limit, any other an API error. Not written yet, it is read again at the next tick; still none
// ERROR_ENTRY_WAIT_S after the failure, it is an API error. An agent that reached the context limit is working
// again, its session to be compacted (compactContext); a tech lead's context is Claude Code's and the account's,
// left as it is: an API error.
async function readError($: EngineInterface, folder: string): Promise<void> {
  const status = await readStatus($, folder)
  if (status.state !== 'stuck' || status.detail !== ERROR_UNREAD) {
    return
  }
  const failed = status.since ?? 0
  const last = (await transcriptPart($, true)).filter(entry => entry.type === 'assistant').pop()
  const stamped = Math.floor(Date.parse(last?.timestamp ?? '') / 1000)
  if (last?.isApiErrorMessage === true && Math.abs(stamped - failed) <= ERROR_ENTRY_S) {
    const isContextLimit = last.error === 'invalid_request' && textOf(last).startsWith(PROMPT_TOO_LONG)
    if (isContextLimit && (await readText($, `${folder}/role`)) !== 'tech-lead') {
      await setState($, folder, 'working', COMPACTING)
      return
    }
    await setState($, folder, 'stuck', last.error === 'rate_limit' ? USAGE_LIMIT : API_ERROR)
    return
  }
  if (Math.floor((await $.clock.now()) / 1000) - failed >= ERROR_ENTRY_WAIT_S) {
    await setState($, folder, 'stuck', API_ERROR)
  }
}

// Compacts the session of an agent whose turn ended on the context limit (COMPACTING, readError), as /compact does,
// whatever the account's auto-compact setting, which the plugin never changes; then wakes it to go on where it
// stopped. A compaction that fails, or that a hook vetoes, leaves it stuck, saying why. A `team` command or the user
// that moved the agent meanwhile has the last word: no wake. Meanwhile the session counts as busy (isCompacting).
async function compactContext($: EngineInterface, folder: string): Promise<void> {
  isCompacting = true
  try {
    let failure = ''
    try {
      const result = await $.session.compact()
      if (result.skip !== undefined) {
        failure = result.skip
      }
    } catch (err) {
      failure = err instanceof Error ? err.message : String(err)
    }
    const status = await readStatus($, folder)
    if (status.state !== 'working' || status.detail !== COMPACTING) {
      return
    }
    if (failure !== '') {
      await setState($, folder, 'stuck', `${CONTEXT_LIMIT} (${firstLine(failure) || 'no reason given'})`)
      return
    }
    await setState($, folder, 'working', TURN_DETAIL)
    void submit($, COMPACTED_WAKE).catch(err => $.ui.log(`team: ${String(err)}`))
  } catch (err) {
    $.ui.log(`team: compact: ${String(err)}`)
  } finally {
    isCompacting = false
  }
}

// A session started as a repository's tech lead that starts or resumes with no record of the plugin (its folder
// gone) registers again, as team role <id> tech-lead does at the skill's start, so the scheduler reads its
// repository's queue again at once. Whether it was started as one is read from what Claude Code recorded of it,
// never from the conversation: the last name it was given is the one the plugin gives a tech lead, or the
// tech lead's skill was invoked in it.
async function registerAgain($: EngineInterface, cwd: string): Promise<void> {
  const end = await transcriptPart($, true)
  const title = end.filter(entry => entry.type === 'custom-title').pop()?.customTitle ?? ''
  const isSkill = (entries: TranscriptEntry[]) =>
    entries.some(entry => {
      const content = entry.message?.content
      return entry.type === 'user' && typeof content === 'string' && content.startsWith('<command-message>') && content.includes(TECH_LEAD_SKILL)
    })
  if (!TECH_LEAD_NAME.test(title) && !isSkill(end) && !isSkill(await transcriptPart($, false))) {
    return
  }
  const ran = await $.process.run(['team', 'role', await $.session.id(), 'tech-lead'], { cwd, timeoutMs: ROLE_MS })
  if (ran.exitCode !== 0) {
    $.ui.log(`team: register the tech lead again: ${(ran.stderr || ran.stdout).trim()}`)
  }
}

// A row of one of the module's own /color or /rename runs: the command's echo or its output.
function isExpected(content: readonly ApiContentBlock[]): boolean {
  if (expected.length === 0) {
    return false
  }
  const text = content.map(block => (block.type === 'text' ? block.text : '')).join('')
  return expected.some(
    x =>
      (text.includes(`<command-name>/${x.command}</command-name>`) && text.includes(`<command-args>${x.args}</command-args>`)) ||
      (text.includes('<local-command-stdout>') && text.includes(x.args)),
  )
}

function emptied(content: readonly ApiContentBlock[]): ApiContentBlock[] {
  return content.map(block => (block.type === 'text' ? { ...block, text: '' } : block))
}

export const register: Register = on => {
  on('session.start', async ($, e, next) => {
    const result = await next(e)
    const isReload = await wasLoaded($)
    // The version loaded now, kept for the session's `version`: in a team session's folder alone. Loaded by a
    // reload to it, the session is told to read its role's rules again.
    await versionOf($)
    const folder = await folderOf($)
    if (!isReload && (await readText($, `${folder}/role`)) === '') {
      await registerAgain($, e.cwd).catch(err => $.ui.log(`team: register the tech lead again: ${String(err)}`))
    }
    const role = await readText($, `${folder}/role`)
    if (role !== '') {
      await noteVersion($, folder)
      await reloadedPrompt($, folder, role)
    }
    // The notes appended before a reload or a restart, still waiting for their request.
    if (role !== '') {
      await readCarried($, folder, isReload)
    }
    await $.command.register({ name: 'team', description: 'Open the team pane: the project, its agents by state, the summary' })
    if (!isBusy) {
      await markTurn($, false)
    }
    $.clock.every(TICK_MS, () => {
      void tick($)
    })
    return result
  })

  // A developer's pane in a developer session, the board anywhere else.
  on('command.run', { command: 'team' }, async $ => {
    if ((await readText($, `${await folderOf($)}/role`)) === 'dev') {
      await openDev($)
    } else {
      await openBoard($)
    }
    return { text: 'Team pane opened.' }
  })

  on('prompt.submit', async ($, e, next) => {
    const kind = e.origin?.kind
    const isUser = kind === 'composer' || kind === 'bridge' || kind === 'slack-ping' || (kind === 'unclassified' && e.isMeta !== true)
    if (!isUser) {
      return next(e)
    }
    try {
      const note = await heardUser($)
      if (note !== undefined) {
        return next({ ...e, context: [...(e.context ?? []), note] })
      }
    } catch (err) {
      $.ui.log(`team: ${String(err)}`)
    }
    return next(e)
  })

  // Each request of the main loop to the model carries its effort: the summary shows it after the model. It
  // carries the notes appended before it, too.
  on('turn.step', async function* ($, e, next) {
    if (e.agentId === undefined) {
      void noteEffort($, e.effort)
      if (pending.length > 0) {
        const notes = pending.splice(0)
        void carriedNow($, notes).catch(err => $.ui.log(`team: note: ${String(err)}`))
      }
    }
    return yield* next(e)
  })

  on('turn.start', async ($, e, next) => {
    if (e.agentId === undefined) {
      isBusy = true
      await markTurn($, true)
      // The background work recorded at the last stop: this turn's stop records it again.
      await update($, background, () => 0).catch(err => $.ui.log(`team: background: ${String(err)}`))
    }
    return next(e)
  })

  // The main loop's stop, never a subagent's: the background work still in flight (noteBackground).
  on('classic.Stop', async ($, e, next) => {
    if (e.agent_id === undefined) {
      await noteBackground($, e.background_tasks ?? []).catch(err => $.ui.log(`team: background: ${String(err)}`))
    }
    return next(e)
  })

  on('turn.complete', async ($, e, next) => {
    const result = await next(e)
    if (e.agentId === undefined) {
      isBusy = false
      await markTurn($, false)
      if (e.reason === 'error' || e.reason === 'refusal') {
        await failedTurn($, e.reason)
      }
      // A turn of the main loop that ended on an API error, never a subagent's, may have stopped on the usage
      // limit: woken when it resets.
      if (e.reason === 'error') {
        await stoppedOnError($).catch(err => $.ui.log(`team: usage limit: ${String(err)}`))
      }
      void tick($)
    }
    return result
  })

  on('session.append', { door: 'command' }, ($, e, next) => {
    if (!isExpected(e.message.content)) {
      return next(e)
    }
    return next({ ...e, message: { ...e.message, content: emptied(e.message.content) } })
  })

  on('ui.render', { component: 'CommandOutput' }, ($, e, next) => {
    if (!hidden.includes(`${e.props.command} ${e.props.args}`)) {
      return next(e)
    }
    const { Box } = $.ui.resolve(e)
    return <Box />
  })

  on('ui.render', { component: 'Pane', requestId: PANE }, async ($, e) => {
    const ui = $.ui.resolve(e)
    const { Box, Text, Button } = ui
    const data: Board = await read($, board)
    // No repository: only a session registered as a tech lead (team role) refreshes the board with its own. Any
    // other knows neither the agents nor the cluster, so it says that instead of showing them empty and stopped.
    if (data.repo === '') {
      return (
        <Box flexDirection="column" paddingLeft={1} paddingRight={1}>
          <Text wrap="wrap">{UNREGISTERED}</Text>
        </Box>
      )
    }
    const now = Math.floor((await $.clock.now()) / 1000)
    // Every agent is drawn: the pane's body scrolls (the wheel, or the keys while the pane has the focus).
    const groups = GROUPS.map(group => {
      const shown = data.rows.filter(row => row.state === group.state)
      return { ...group, count: shown.length, shown }
    }).filter(group => group.shown.length > 0)
    const columns = Math.max(24, e.props.bodyColumns)
    const project = data.repo.split('/')[1] ?? '...'
    const title = titleRows(project, columns)
    const summary = data.summary
    // Above 90%, a usage window's line alternates with when it resets, a few seconds each.
    const usageText = (u: { text: string; alt: string }) => (u.alt !== '' && Math.floor(now / ALTERNATE_S) % 2 === 1 ? u.alt : u.text)
    const items: Item[] =
      summary === null
        ? [{ label: '', value: 'the dispatcher has not written its summary yet' }]
        : [
            { label: 'developers', value: summary.developers },
            { label: 'queue', value: summary.queue },
            { label: 'main CI', value: summary.ci },
            // The tech lead's own model, which the user picks with /model; the agents run on the default.
            { label: 'model', value: withEffort(modelName(await read($, model)) || '?', await read($, effort)) },
            { label: 'usage 5h', value: usageText(summary.usage5h), look: toneLook(summary.usage5h.tone) },
            { label: 'usage 7d', value: usageText(summary.usage7d), look: toneLook(summary.usage7d.tone) },
          ]
    const bottom = summaryRows(items, columns)
    const machines = clusterRows(data.cluster, columns, now)
    // The agents' columns, aligned across the groups: each name on the background of its state, then its stage,
    // how long it has been in its state and its machine; a stuck one's row ends with what it is stuck on.
    const ages = new Map(data.rows.map(row => [row.id, row.since > 0 ? age(row.since, now) : '']))
    const nameWidth = Math.max(0, ...data.rows.map(row => [...row.label].length))
    const stageWidth = Math.max(0, ...data.rows.map(row => row.stage.length))
    const ageWidth = Math.max(0, ...[...ages.values()].map(text => text.length))
    const restOf = (row: BoardRow) =>
      [
        `${' '.repeat(nameWidth - [...row.label].length)}  ${[...(stageWidth > 0 ? [row.stage.padEnd(stageWidth)] : []), (ages.get(row.id) ?? '').padStart(ageWidth), row.machine].join('  ')}`.trimEnd(),
        ...(row.detail !== '' ? [row.detail] : []),
      ].join('  ')
    const version = await versionOf($)
    const newer = await read($, latest)
    const footer = version === '' ? 'team' : `team ${version}`
    // A newer version published: the foot offers it, and a click on update runs /team:update.
    const offer = newer === '' ? '' : ` · ${newer} available · `
    const offerAction = newer === '' ? '' : 'update'
    const draw = (rows: Row[], key: string) => drawRows($, ui, rows, key)
    return (
      <Box flexDirection="column">
        {title === null ? <Text bold>{project}</Text> : draw(title, 'title')}
        {/* The folder this tech lead was registered from is gone: what to do, first. */}
        {data.cwdGone !== '' && (
          <Box paddingLeft={1} paddingRight={1} marginTop={1}>
            <Text wrap="wrap" {...LOOKS.alert}>
              {`The folder this tech lead was registered from is gone: ${data.cwdGone}. ${REGISTER_AGAIN}`}
            </Text>
          </Box>
        )}
        {/* The agents, one column in from each side of the pane. */}
        <Box flexDirection="column" paddingLeft={1} paddingRight={1}>
          {data.rows.length === 0 && <Text dimColor>No agents at work.</Text>}
          {groups.map(group => (
            <Box key={group.state} flexDirection="column" marginTop={1}>
              <Text bold>
                {group.title} ({group.count})
              </Text>
              {group.shown.map(row => {
                const look = BACKGROUNDS[row.state] ?? { bg: 'gray', fg: 'white' }
                return (
                  <Box key={row.id} flexDirection="row">
                    <Text backgroundColor={look.bg} color={look.fg}> {row.label} </Text>
                    <Text dimColor>{restOf(row)}</Text>
                  </Box>
                )
              })}
            </Box>
          ))}
        </Box>
        {/* The cluster's machines, between the agents and the summary. */}
        <Box flexDirection="column" marginTop={1}>
          {machines !== null
            ? draw(machines, 'cluster')
            : !data.cluster.running
              ? (
                  <Button key="daemon" plain onPress={() => startDispatcher($)}>
                    <Text {...LOOKS.alert}>{DAEMON_STOPPED}</Text>
                  </Button>
                )
              : clusterEntries(data.cluster, now).flatMap(entry =>
                  entry.lines.map((line, l) =>
                    l === 0 ? (
                      <Text key={`cluster-${entry.name}`}>
                        <Text dimColor>{entry.name}</Text> <Text {...LOOKS[entry.look]}>{entry.status}</Text>
                        {line
                          .slice(1)
                          .map(part => ` · ${part}`)
                          .join('')}
                      </Text>
                    ) : (
                      <Text key={`cluster-${entry.name}-${l}`}>{`  ${line.join(' · ')}`}</Text>
                    ),
                  ),
                )}
        </Box>
        <Box flexDirection="column" marginTop={1}>
          {bottom === null
            ? items.map(item => (
                <Text key={`summary-${item.label}`}>
                  <Text dimColor>{item.label.padEnd(11)}</Text> <Text {...LOOKS[item.look ?? 'text']}>{item.value}</Text>
                </Text>
              ))
            : draw(bottom, 'summary')}
        </Box>
        {/* An empty row, then the version: a Text holding a space, since an empty one takes no height. */}
        <Text> </Text>
        {newer === '' ? (
          <Text dimColor>
            {' '.repeat(Math.max(0, Math.floor((columns - footer.length) / 2)))}
            {footer}
          </Text>
        ) : (
          <Box flexDirection="row">
            <Text dimColor>
              {' '.repeat(Math.max(0, Math.floor((columns - footer.length - offer.length - offerAction.length) / 2)))}
              {footer}
            </Text>
            <Text color="yellow">{offer}</Text>
            <Button key="update" plain onPress={() => startUpdate($)}>
              <Text color="yellow" bold underline>
                {offerAction}
              </Text>
            </Button>
          </Box>
        )}
      </Box>
    )
  })

  // A developer's pane, in the board's look: the title dialog, the rows behind a dim label column, the
  // summary dialog, the plugin's version at the foot.
  on('ui.render', { component: 'Pane', requestId: DEV_PANE }, async ($, e) => {
    const ui = $.ui.resolve(e)
    const { Box, Text, Link } = ui
    const data: Dev = await read($, dev)
    const now = Math.floor((await $.clock.now()) / 1000)
    const columns = Math.max(24, e.props.bodyColumns)
    const project = data.repo.split('/')[1] ?? '...'
    const title = titleRows(project, columns, `DEV #${data.issue || '?'}`)
    // The rows, one column in from each side of the pane: what follows the label has the rest.
    const room = Math.max(8, columns - 2 - LABEL_WIDTH)
    const label = (text: string) => <Text dimColor>{text.padEnd(LABEL_WIDTH)}</Text>
    const lines = (name: string, text: string, look: Look = 'text') =>
      wrap(text, room).map((part, i) => (
        <Text key={`${name}-${i}`}>
          {label(i === 0 ? name : '')}
          <Text {...LOOKS[look]}>{part}</Text>
        </Text>
      ))
    // Before GitHub was read once: three dots; a read that found nothing: a question mark.
    const unread = data.read === 0
    const issueUrl = data.repo === '' || data.issue === 0 ? '' : `https://github.com/${data.repo}/issues/${data.issue}`
    const push = data.push
    const short = (sha: string) => sha.slice(0, 7)
    // The runs of the commit pushed, judged as team main-ci does; three dots until GitHub was read for it.
    const runs =
      push === null
        ? { text: '', look: 'text' as Look }
        : push.runs === null
          ? { text: 'runs ...', look: 'text' as Look }
          : push.runs.total === 0
            ? { text: 'no runs', look: 'text' as Look }
            : push.runs.failed > 0
              ? { text: `runs failed: ${push.runs.failed} of ${push.runs.total}`, look: 'alert' as Look }
              : push.runs.pending > 0
                ? { text: `runs going: ${push.runs.pending} of ${push.runs.total}`, look: 'text' as Look }
                : { text: 'runs green', look: 'ok' as Look }
    const pr = data.pr
    const checks =
      pr === null
        ? { text: '', look: 'text' as Look }
        : pr.checks.total === 0
          ? { text: 'no checks', look: 'text' as Look }
          : pr.checks.failed > 0
            ? { text: `checks failed: ${pr.checks.failed} of ${pr.checks.total}`, look: 'alert' as Look }
            : pr.checks.pending > 0
              ? { text: `checks running: ${pr.checks.pending} of ${pr.checks.total}`, look: 'text' as Look }
              : { text: 'checks green', look: 'ok' as Look }
    const many = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`
    const work = data.work === null ? '?' : `${many(data.work.commits, 'commit')} · ${many(data.work.files, 'file')} · +${data.work.added} -${data.work.removed}`
    const look = BACKGROUNDS[data.state] ?? { bg: 'gray', fg: 'white' }
    const items: Item[] = [
      { label: 'checkout', value: data.checkout || '?' },
      { label: 'review', value: data.review || '?' },
      { label: 'main CI', value: data.ci || '?' },
      { label: 'model', value: withEffort(modelName(await read($, model)) || '?', await read($, effort)) },
    ]
    const bottom = summaryRows(items, columns)
    const version = await versionOf($)
    const footer = version === '' ? 'team' : `team ${version}`
    return (
      <Box flexDirection="column">
        {title === null ? <Text bold>{project}</Text> : drawRows($, ui, title, 'title')}
        <Box flexDirection="column" paddingLeft={1} paddingRight={1} marginTop={1}>
          <Text>
            {label('ISSUE')}
            {issueUrl === '' ? '...' : <Link href={issueUrl}>{cut(`#${data.issue} ${data.title}`, room)}</Link>}
          </Text>
          {lines('STATUS', data.status || (unread ? '...' : '?'))}
          {lines('BRANCH', `${data.branch || '?'} · ${data.head === '' ? 'not pushed' : `pushed ${short(data.head)}`}`)}
          {data.byPr ? (
            pr === null ? (
              lines('PR', 'none yet')
            ) : (
              <Box flexDirection="column">
                <Text>
                  {label('PR')}
                  <Link href={pr.url}>{cut(`#${pr.number} ${pr.title}`, room)}</Link>
                </Text>
                <Text>
                  {label('')}
                  {pr.state.toLowerCase()} · <Text {...LOOKS[checks.look]}>{checks.text}</Text>
                </Text>
              </Box>
            )
          ) : push === null ? (
            lines('PUSH', 'none yet')
          ) : (
            <Box flexDirection="column">
              <Text>
                {label('PUSH')}
                {push.url === '' ? short(push.sha) : <Link href={push.url}>{short(push.sha)}</Link>}
                {` on ${push.base || '?'}`}
              </Text>
              <Text>
                {label('')}
                <Text {...LOOKS[runs.look]}>{runs.text}</Text>
              </Text>
            </Box>
          )}
          {lines('WORK', work)}
          <Text>
            {label('STATE')}
            <Text backgroundColor={look.bg} color={look.fg}>
              {' '}
              {`${VERBS[data.state] ?? (data.state || '?')} ${age(data.since, now)}`}{' '}
            </Text>
          </Text>
          {data.detail !== '' && lines('', data.detail)}
        </Box>
        <Box flexDirection="column" marginTop={1}>
          {bottom === null
            ? items.map(item => (
                <Text key={`summary-${item.label}`}>
                  <Text dimColor>{item.label.padEnd(11)}</Text> <Text>{item.value}</Text>
                </Text>
              ))
            : drawRows($, ui, bottom, 'summary')}
        </Box>
        {/* An empty row, then the version: a Text holding a space, since an empty one takes no height. */}
        <Text> </Text>
        <Text dimColor>
          {' '.repeat(Math.max(0, Math.floor((columns - footer.length) / 2)))}
          {footer}
        </Text>
      </Box>
    )
  })
}
