// The values the hooks module keeps in $.state, drawn by the board pane of a tech lead and by the pane of a
// developer.

export type BoardRow = {
  id: string
  // What the board shows: "tech lead", "tech lead admin-app", "dev #318", "review #42", "qa #42", "spike flaky ci".
  label: string
  role: string
  state: string
  place: string
  // Where the issue stands, for a developer, a reviewer or a QA agent: in progress, in review.
  stage: string
  detail: string
  since: number
}

export type BoardSummary = {
  checkout: string
  developers: string
  queue: string
  ci: string
  // How long the plan usage lasts at this pace, as clessidra estimates it, per window: the text, and its
  // tone (ok: it lasts, alert: it runs out first, text: too early to say).
  usage5h: BoardUsage
  usage7d: BoardUsage
}

// alt, when set (above 90% used), alternates with text on the board: when the window resets.
export type BoardUsage = { text: string; alt: string; tone: string }

// This repository's dispatcher on this machine: running when its last cycle is recent.
export type BoardDispatcher = {
  running: boolean
  version: string
}

export type Board = {
  dispatcher: BoardDispatcher
  repo: string
  rows: BoardRow[]
  summary: BoardSummary | null
  // How the repository's issues reach its default branch by default (scripts/mode.sh): trunk, pr, or '' while
  // none was chosen.
  mode: string
  // The folder this tech lead was registered from (role.sh's `cwd`) when it is gone, '' while it is there: the
  // board says so, and to register again from the main checkout.
  cwdGone: string
  updated: number
}

// The workflow runs of a commit, as GitHub listed them: how many, how many failed, how many still running.
export type DevRuns = { total: number; failed: number; pending: number }

// A developer's push to the default branch (scripts/push.sh): the commit pushed, where it is on GitHub, and
// its runs, null until GitHub was read for that commit.
export type DevPush = {
  sha: string
  base: string
  url: string
  runs: DevRuns | null
}

// The pull request of a developer whose issue carries the label pr, as GitHub listed it for its branch.
export type DevPr = {
  number: number
  title: string
  url: string
  // As GitHub writes it: OPEN, MERGED, CLOSED.
  state: string
  // The checks of its head: how many, how many failed, how many still running.
  checks: { total: number; failed: number; pending: number }
}

// The developer's branch against the default branch, from git in its worktree.
export type DevWork = { commits: number; files: number; added: number; removed: number }

// What a developer's pane shows: its issue, branch and pushed head, its push to the default branch and its
// run, or its pull request and its checks for an issue with the label pr, its work and state, and its summary.
export type Dev = {
  repo: string
  issue: number
  title: string
  branch: string
  // The branch's head on the repository's remote, as git in the worktree last saw it; '' when it is not there
  // (never pushed, or deleted once the work went to the default branch).
  head: string
  // The issue's own GitHub status (Todo, In progress, In review, Done), '' when unknown.
  status: string
  // null before the work is pushed to the default branch.
  push: DevPush | null
  // The issue carries the label pr: it reaches the default branch through its pull request.
  byPr: boolean
  // null when the branch has no pull request yet, or the issue does not carry the label pr.
  pr: DevPr | null
  // When GitHub was last read for the status, the runs and the pull request, 0 before the first read.
  read: number
  // null when git could not tell.
  work: DevWork | null
  state: string
  detail: string
  since: number
  checkout: string
  review: string
  ci: string
  updated: number
}

declare module 'claude-code' {
  interface PluginState {
    // latest: the plugin's newest published version, when it is newer than the one running, else ''.
    // model: this session's model, as /model shows it, and effort: the level its last request to the model
    // carried ('' before the first), for the board's summary and the developer's.
    // dev: a developer session's pane.
    // loaded: true once the module started in this process; a reload keeps it, a new process starts without it.
    team: { board: Shaped<Board>; dev: Shaped<Dev>; latest: string; model: string; effort: string; loaded: boolean }
  }
}
