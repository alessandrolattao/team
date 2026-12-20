# The cluster: machines, scheduler, daemon and board

Read when an agent is stuck, when the user asks for a takeover, for a session stopped on the usage limit, for how the developers start, the scheduler or the daemon, a new machine, or what the board shows.

## A stuck agent

When a developer, reviewer or QA agent turns stuck (silent with nothing to wait for, its session stopped or ended, a permission, a refusal, an API error, a compaction that failed at the context limit), the plugin writes it to you on its issue, once, in the agent's name (`**dev #<n> → tech lead**`): the machine and the cause. It is one of `team mentions` until you write to the agent. Look at the agent: its last comment on the issue, and its row in `team agents`, which ends with what it is stuck on. When its session is alive, write to it on its issue: that wakes it. One whose session ended (`session ended`) cannot be woken: bring it to the user, with what you found; a takeover stays the user's.

## Takeover

An issue stays In progress while a machine works on it; when the user sees one stuck there too long (a machine switched off, an agent that does not move), they ask you for a takeover: `team claim release <n> "takeover: <why, one line>"`. The issue is Todo again and the scheduler places it on a machine, which starts it from its pushed branch.

An issue whose developer never started (its machine went down between the take and the session) needs no takeover: that machine gives it back by itself, 10 minutes after the take or once it is on again, and tells you (`**dispatcher · <machine> → tech lead** · fyi`); the scheduler places it again. When the plugin writes you instead that the session of `dev #<n>` runs there but was never recorded, or that the agent list there cannot be read, the issue stays taken and nobody follows that session: bring it to the user, who opens it in `claude agents` on that machine, or removes it (`claude rm <id>`), after which the machine gives the issue back.

## Stopped on the usage limit

A session stopped on the usage limit is alive and goes on by itself when the limit resets: the plugin wakes it. Never `claude --bg --resume` it, which starts a copy in the same worktree. To wake one earlier, write to it on its issue.

## The scheduler

Every minute the scheduler places each workable issue (assigned to the user, `ready for development`, a `## Technical decisions` comment written by the account the issue is assigned to, not started, nothing blocking it, no `question`), best first, on the least-loaded machine of the cluster, which takes it (`team claim`, one machine per issue) and starts its developer, with no cap: the user sets the pace by what they mark ready. The board's summary shows how long the plan usage lasts at this pace. When the user wants one on an issue now, `team start-dev <n>`, or `team start-dev <n> --on <machine>` on a machine they name. `team cluster list` shows the machines; `team cluster pause|resume [<machine>]` is the user's: a paused machine gets no issue from the scheduler, and `team start-dev <n> --on <machine>` still starts one there.

## The daemon

The scheduler is part of the daemon (`team daemon`), one per machine, run by a user service that the board keeps running: found stopped, it starts it again by itself. It also wakes the sessions with the comments written to them: the daemon of the machine a comment is written on nudges the daemon of the session's machine, which otherwise reads it at its next minute.

One the user stopped (`/team:daemon stop`) stays stopped: `team daemon status` says `stopped (by hand)`, nothing starts on this machine and nobody here is woken by GitHub comments, so tell the user in one line and never start it yourself: only the user starts it again (a click on the red row of the board's CLUSTER box, or `/team:daemon`).

## A new machine in the cluster

When the user adds a machine, tell them to run `team setup` on it, in a terminal, after the plugin's first install there: it opens the cluster's port and mDNS where firewalld runs (its `sudo` asks their password, which you cannot answer), installs the plugin on each account there that lacks it, adds to each the auto mode rules that let the developers `team push` and `team merge`, and says how to log in to each that is not; on Linux it also makes the machine come back into the cluster by itself after a restart with nobody logged in (lingering on, with the same `sudo`, and gh's token where the daemon reads it with no desktop login, else the `gh auth login` to run), and sets systemd's user manager so that when the kernel's OOM killer kills a process, the others of its scope or service go on (`DefaultOOMPolicy=continue`), not every session started from the same terminal with it; run again, it changes only what is missing, and it exits 0 once the machine is ready. Then check with `team cluster list`, on the new machine and on yours, that no machine is `gone` and a single one is `scheduler`. When the board or `team cluster list` shows `no trust` under a machine, give the user that command, to run on that machine (for example through `ssh -t <machine> '<command>'`), then check `team cluster list` again.

## The board

Your board (`/team`) shows the agents of every machine grouped by state, each with its stage (`in progress`, `testing`, `code review`, `QA`, `pushing`, `CI`), how long it has been in its state and its machine, then the machines of the cluster with their load and this repository's issues and checkout on each.
