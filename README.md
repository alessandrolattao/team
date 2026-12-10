# team

A development team of Claude Code sessions for one repository, as a [Claude Code](https://code.claude.com) plugin. You are the product owner: you decide what to build and take the technical decisions. The team does the rest.

```sh
claude --bg --name "tech lead" "/team:tech-lead"   # the one you talk to, one per repository
```

## Who is in the team

- **The tech lead**, the session you talk to, one per repository: every question about the repository's issues reaches it. It designs with you, prepares its issues, smooths its developers' work, and starts **spikes** (`<repo> · spike · <topic>`), read-only background sessions, for the technical analyses you ask for. An analysis or an opinion it brings you is a few lines in its chat, pointing to the spike's report when there is one; it becomes an artifact page (the answer first, the diagrams of how it works, a table of the options with costs, risks and its recommendation, what is decided and what is open) only when you ask for one, and the page's link stays on the issue the analysis is about. It never develops. New issues and the first technical decision of an issue are always taken with you; on an issue that already has decisions it takes the next ones when they follow from those and it has no doubt. A change that fits in one commit never gets an issue of its own: it goes as one more commit of an open issue on the same topic or files, or as a line of the repository's single `Small changes` issue, which becomes work of its own when you say so.
- **Developers** (`<repo> · dev #<n> · <title>`), one per issue, in their own worktree. A developer reads the issue and its `## Technical decisions`, builds and tests the change on the issue's branch, asks for its code review when the issue carries the label `review`, then brings it to the default branch the way the issue says, watches the run of its push or of its pull request's merge, closes the issue with what it tried and tells the tech lead. Whatever needs the running stack (sst dev, a server) runs in the main checkout, one agent at a time, through a lock with a queue. The work reaches the default branch only when everything is done (tests, code review and QA when the issue carries their labels): what runs there after the push or the merge is the guarantee, and a red default branch stops nobody. A repository works in one of two modes, its issues' default, which you choose with `/team:mode` and the tech lead follows by the label `pr`:
  - **Trunk-based with short-lived branches**: the issue's branch is rebased and pushed straight to main, no pull request (`team push`: a fast-forward through the repository's pre-push hook, the branch deleted once pushed);
  - **GitHub Flow**, for an issue with the label `pr`: the issue's branch reaches main through a pull request, merged once its checks pass (`team merge`: a merge commit by default, or the method the repository's instructions ask for; the branch deleted once merged).
- **Reviewers** (`<repo> · review #<n> · <title>`) for the issues with the label `review`, which the tech lead adds when you ask for a code review (it proposes one for what is complex): when the developer asks for it, a session of its own reviews the code of its pushed branch, before it reaches the default branch: does it do what the issue asks (its decisions and acceptance criteria are the specification, never questioned), is it correct and tested, does it follow the repository's patterns and standards, does it leave the libraries it imports as they are. Each round is a new reviewer. An issue without the label reaches the default branch with no code review.
- **QA agents** (`<repo> · qa #<n> · <title>`) for the delicate issues, the ones with the label `qa`: a second agent tests the developer's branch in the main checkout, last, once the code review passed when the issue carries `review`, and before its work reaches the default branch. After a fail it waits for the fix and goes on where it stopped.

Developers start by themselves. Every minute the scheduler (a process, not a model) places each workable issue on a machine, which starts its developer: assigned to you, labelled `ready for development`, nothing blocking it, no `question`, best priority first. There is no cap: what is ready is what you want built, so you decide the pace by what you mark ready. The board's summary shows how long the plan usage lasts at this pace, as [clessidra](https://github.com/alessandrolattao/clessidra) estimates it.

Each machine runs one daemon (`team daemon`), for every repository: it is the machine in the cluster of your machines (see Several machines), the scheduler when it is its turn, and for each repository with a session there it wakes the sessions with the comments written to them and keeps the board's summary. A user service runs it, which the install registers (a systemd user unit, `team.service`, on Linux; a launch agent, `team.daemon`, on macOS): it starts at login and goes on with no Claude Code session open. Stopping or restarting it stops the daemon alone: the Claude sessions it started go on. `/team:daemon stop` stops it until you start it again yourself: click the red `daemon stopped · click to start` row in the board's CLUSTER box, or run `/team:daemon` (`status` tells). The tech lead starts it again when it finds it stopped, unless you stopped it. After a plugin update, `/team:update` restarts it on the new version.

Developers, reviewers, QA agents and spikes start on the account's default model (`--model default`), whatever model the settings pick, and with no subagents (`--disallowedTools Agent`): each is an agent with its own role. Only the tech lead starts a subagent, when you ask for one. A spike runs on Fable only when you choose it with the tech lead for that analysis. The tech lead's own model is yours to pick with `/model`, and the board's summary shows it with its effort (`Opus 5.5 (xhigh)`).

## GitHub is where the team talks

Every exchange about an issue is a comment on it. Its first line says who writes to whom (`**dev #42 → tech lead**`), and the plugin wakes the session it is written to. The daemon of the machine it is written on nudges the machines of that session, which read it at once; a nudge that does not arrive leaves it to their daemon's next minute. No agent takes another's word for it: what one claims is checked against the code, the logs or GitHub before anyone acts on it or repeats it. You talk only with the tech leads, in their chat: the agents write to each other and to the tech lead, never to you. A tech lead answers what it already knows and brings you the rest; when it waits on you, Claude Code notifies you. The one exception is a permission prompt inside an agent's session, which needs your click there. A tech lead prepares only its own repository's issues: on another repository it reads and writes issues and comments, signed with its own repository so that repository's tech lead is woken, but never touches its code, its technical decisions or its labels for development, and what belongs on no issue goes to that tech lead's inbox.

## Colors and the board

Every session has the color of its state, in `claude agents` too:

- **cyan**: working;
- **purple**: waiting on another agent or on the main checkout;
- **yellow**: the tech lead waits on you (only the tech lead: the agents never do);
- **red**: stuck (its session died, a turn failed, it waits for a permission prompt, or a developer, reviewer, QA agent or spike has been silent for 20 minutes with nothing to wait for);
- **green**: idle, a tech lead with nothing in progress, waiting for work;
- **no color**: done. It goes away soon after, with its worktree; its conversation stays (`claude --resume`).

A color changes between turns: during a long turn the list shows the state of the turn before. The **board** beside a tech lead, a pane that opens by itself on a wide terminal or with `/team`, is always live: the project's name in a TEAM dialog, as in the DOS programs of the 80s and 90s, then the agents of the repository on every machine, grouped by state (waiting on you, working, waiting on others, stuck, idle), one line each: its name on the color of its state, its stage (`in progress`, `testing`, `code review`, `QA`, `pushing`, `CI`), how long it has been in its state and the machine it runs on. Below them a CLUSTER dialog in the same style, one entry per machine: on (green), paused (yellow) or gone (red) and since when, `here` for this one, `scheduler` for the one that runs it, its CPU and RAM, this repository's issues on it, and its main checkout with who holds it and who is queued for it; while this machine's daemon does not run, one red row, `daemon stopped · click to start`, a click on which starts it. At the bottom a SUMMARY dialog with the repository's mode, the developers at work, the queue, the default branch's CI, the tech lead's model and how long the plan usage lasts (green when it lasts until the reset; red when it runs out first, with when, or once it ran out, with when it resets; above 90% the line alternates with when the window resets, a few seconds each). When it does not fit, it scrolls (the wheel, or the keys while it has the focus). To open an agent, pick it in the agent view (← on an empty prompt): the names are the same. A developer has a pane of its own in the same style, opened the same way: its issue and the issue's own status, its branch with its head as pushed, its push to the default branch with the runs of that commit, or, for an issue with the label `pr`, its pull request with its state and its checks (the issue, the commit and the pull request open in the browser when clicked), its work against the default branch (commits, files, lines added and removed), its state, and a SUMMARY with the checkout, the code review and QA, the default branch's CI and its model.

## Rules

A rule holds for everyone, on every machine. A general one lives in this plugin, in what each role is told; one about a project lives in that repository's own instructions (its `CLAUDE.md` and skills), which the developers read before they work. When you give the tech lead a rule that holds from now on, it takes it to the right place: a general one as an issue on this plugin's repository; one about a project, when it fits in one commit, as one more commit of an open issue on the same files or a line of that repository's `Small changes` issue, and as an issue of its own only when it does not fit.

## Several machines

The team works from several machines of a LAN at once, the machines of a cluster: keep the tech lead on the machine you talk to it from, and install the plugin on each of the others. Each machine's daemon puts the machine on the cluster's members list when it starts: its peer ID, the public part of the machine's own key (`~/.local/state/team/cluster/key`), on a secret gist of your GitHub account (`team cluster` its description). The daemons find each other on the LAN with mDNS and talk only there, on port 47100, TCP and UDP (`TEAM_PORT` to choose another): the install adds no firewall rule, so where a firewall runs, open that port and mDNS (UDP 5353) to the LAN: with firewalld, run `sudo firewall-cmd --permanent --add-service=mdns --add-port=47100/tcp --add-port=47100/udp && sudo firewall-cmd --reload` on every machine of the cluster (your `TEAM_PORT` in place of 47100 when you set one), then restart the daemon of one of them, `systemctl --user restart team.service`. A daemon lets in only the machines on the members list, from an address of its own LAN.

- **Presence.** Every 10 seconds each machine tells the others how it stands: on or paused, its CPU and RAM, its accounts (whether each is ready there, and its plan usage), its sessions (those not done by their address too, `tech lead`, `dev #42`, live or not: where the nudges for them go), its main checkouts and their paths, and the repositories whose path it cannot host. A machine silent for 30 seconds, or whose connection drops, is gone.
- **The scheduler** runs on the machine with the lowest peer ID among those on or paused; a daemon that just started waits 30 seconds, to hear the others, before it runs it. It reads the queue of every repository with a tech lead in the cluster and places each workable issue on the machine with the fewest live sessions, then the lowest CPU, then the lowest RAM; never on a paused or gone machine, nor on one where the repository's account is not ready, nor on one that cannot host the repository at its path, nor, for 10 minutes, on one that refused the issue or lost its take; when no machine can take it, the issue waits. The machine checks the issue on GitHub, takes it and starts its developer, on that account; it refuses the issue when that account is not ready there when it arrives.
- **Accounts.** `~/.config/team/accounts.json` (`$XDG_CONFIG_HOME/team/accounts.json`) gives each GitHub owner listed the Claude Code account its repositories run on, by that account's folder, a leading `~` the home:

  ```json
  { "example-org": "~/.claude-work", "example-user": "~/.claude" }
  ```

  Every session of a repository (developer, reviewer, QA, resumed) starts on the account the file lists for its owner on that machine; else on its tech lead's account there; else on the default one (`~/.claude`). The daemon reads the file every minute: one that is not valid is not used, the last good one stays, and its log says why. An account is ready on a machine when its folder is there, `claude auth status` says it is logged in, and its 5-hour window has not run out. **`team accounts`** prints the file, and whether each account is ready on this machine, or why not.
- **The same accounts on every machine.** The accounts' configuration, the accounts file and each account's folder with its settings, travels with your dotfiles; the credentials never do: log in to each account once on each machine, with `/login` in a Claude Code session started on it (`CLAUDE_CONFIG_DIR=~/.claude-work claude`).
- **The same path on every machine.** A repository's main checkout is at the same path on every machine, so its sessions' memory, which Claude Code keeps by path, belongs to the same project everywhere. Each daemon keeps the last path announced for each repository, a tech lead's first, across restarts. A machine without the checkout clones it there over SSH (`git@github.com:<owner>/<name>.git`), which needs an SSH key usable without an agent: a service has none. A machine that cannot create that path (a file there, a folder there that is not empty and not a checkout, a parent it cannot write) gets no issue of that repository, and its daemon log says why. While no path of a repository is known, its issues go only to a machine with a checkout of it. Clones an older version made in the team's data folder (`~/.local/share/team/repos/`) are left as they are.
- **Memory.** Each account's memory (`<account folder>/projects/*/memory/`, Claude Code's auto memory), for the default account and the accounts file's, is kept in sync between the machines on or paused that have that account's folder. A change goes to the others once its file has been quiet for a second; a machine that comes back, or whose daemon starts again, catches up with what changed meanwhile, and the daemons compare their memory every 10 minutes. A removal goes too, and is remembered for 30 days, so it does not come back. Only the files directly in a `memory/` folder go, up to 1 MiB each. A file changed on two machines while apart: the newer stays on both, and the other is kept beside it as `<name>.conflict-<machine>.md`, after the machine it was on, for you to merge and remove; `MEMORY.md`, the index, is never in conflict: it gets the newer's lines, then the other's it lacks. **`team memory status`** shows, for each account, its memory folders, its last sync with each machine, and the conflict files there.
- **`team cluster list`**: each machine, on, paused or gone (since when), its CPU and RAM, its developers' issues. **`team cluster pause [<machine>]`** gives a machine no new issue while its sessions finish their work (this one when none is named; a restart keeps it paused), **`team cluster resume [<machine>]`** turns it on again, **`team cluster remove <machine>`** takes it off the members list (its daemon puts it back when it starts again).
- **`team start-dev <n> [--on <machine>]`**: a developer on an issue now, ahead of the queue, on the least-loaded machine or the one named; the issue need not be workable, only open, without a developer and not taken by another machine than the one it is placed on, which starts it as its own. When the machine is paused or gone, or none can take it, the start waits and is placed as soon as it can be.

- **One machine per issue.** A workable issue is `ready for development` and not started (its own GitHub status is not In progress, In review or Done). Before it starts a developer, a machine takes the issue with a comment, `**dispatcher · <machine>** takes #<n>`, and waits 30 seconds: the oldest take still standing wins, sets the issue's status to In progress (the project's Status follows, when the issue is on a board), and starts; any other deletes its take. The developer sets In review once its work is done and waits for its code review, its QA, its pull request's checks or its run on the default branch, and closes the issue once that run is green or has no CI.
- **Takeover.** An issue stays In progress while a machine works on it, gone or not: no machine takes over another's issues by itself. When one stays there too long (a machine switched off), tell the tech lead to take it over: it releases the issue (`**tech lead** releases #<n>`), which is Todo again, and the scheduler places it again, from its pushed branch.
- **The board** shows the agents of every machine that is not gone, with their state and stage as their machine announces them, and the machines themselves in its CLUSTER box: state and load are the same on every tech lead's board, the issues each board's own repository's.
- **One GitHub account.** Every machine uses yours, and its hourly API allowance: the daemon reads little (new comments, the queue and the members list each minute, the default branch's CI every 5 minutes).
- **The main checkout** is per machine, so tests that need the running stack run on several machines at once. When the repository's tests share cloud resources (an `sst dev` stage), give each machine its own, in the repository's setup.

### Compatibility

Machines may run different versions of the plugin for a while: the lines they exchange are a contract, which only ever grows. A reader ignores what it does not know, and nothing changes meaning.

- `**<from> → <to>**`, the first line of a team message, with ` · fyi` after it when no answer is owed;
- `**dispatcher · <machine>** takes #<n>` and `**<who>** releases #<n>`, the takes;
- `<!-- team · <from> -->`, the hidden last line of a comment a session writes for the record, to nobody in particular (an issue's technical decisions, findings): not the user's;
- the issue's own status: Todo, In progress, In review, Done.

## When something goes wrong

After a restart of the machine, the daemon starts again with its user service (unless you had stopped it), the first Claude Code session that starts resumes the tech leads that were running, and the daemon resumes the developers, reviewers and QA agents. When a session meets a problem of the plugin itself, it reports it as an issue on this repository, describing the plugin only.

## Install

```
/plugin install team --marketplace alessandrolattao/team
```

The plugin's commands are one binary, `team`: the first Claude Code session after the install (and after each update) installs the binary of the plugin's version, from this repository's GitHub releases, checked against the release's sha256 checksums. To install or update it by hand:

```sh
curl -fsSL https://raw.githubusercontent.com/alessandrolattao/team/main/install.sh | sh   # the latest release
sh install.sh 0.9.0                                                                       # a given one
```

It goes into `~/.local/bin/team` (`TEAM_BIN_DIR` to choose another folder), which must be on the `PATH` Claude Code runs with; the script says when it is not. Each time it installs a binary, it registers the daemon's user service with the `PATH` it runs with, and restarts it on the new binary; a daemon you stopped stays stopped.

Needs:

- Claude Code with background sessions (`claude --bg`, `claude agents`) and plugin hooks modules (`modules` in `hooks/hooks.json`, an early-access API).
- Linux or macOS, on amd64 or arm64, with `curl` to install `team`.
- [`gh`](https://cli.github.com), logged in (with the `gist` scope, for the members list), and `git`; an SSH key for GitHub usable without an agent, on a machine that clones a repository.
- [clessidra](https://github.com/alessandrolattao/clessidra) to read the plan usage (without it, one developer at a time).
- In each Claude Code account that runs the team, an auto mode rule in its user settings (`autoMode.allow` in `~/.claude/settings.json`, or in the `CLAUDE_CONFIG_DIR` of that account) that allows the developers' push to the default branch with `team push`, and, where a repository is in GitHub Flow or an issue carries the label `pr`, a second one for the merge of a pull request with `team merge`: in auto mode, Claude Code's classifier can refuse them otherwise. The tech lead offers to add each, once per account, and on your yes gives you the command to run (`team automode add`, `team automode merge add`), which adds it keeping the built-in rules and the rest of the file.

## The team command

Every command the sessions and the plugin's hooks run is `team <command>`: `team comment`, `team push`, `team daemon`, `team cluster`, `team checkout-scheduler` and the rest (`team --help` lists them). The briefs and skills say which session runs which; you run one yourself only when the tech lead gives you a command, such as `team automode add`. `team version` prints the binary's version (`dev` for a build from source).

How a repository is developed and tested comes from the repository itself: its CLAUDE.md files and skills. Priority and Effort are GitHub organization issue fields; repositories of a personal account have none.

## Updating

After a new version is published, run `/team:update` in any Claude Code session on each machine; a tech lead's board looks for one every 30 minutes and offers it at its foot, where a click on `update` does the same. It updates the plugin on every account the team uses there, installs the new version's `team`, and restarts the daemon when it runs. Every live team session then reloads the new version in place, between turns, and reads its role's rules again: no session restarts, so a chat you are attached to stays where it is. A session started by a version before 0.5.8, which cannot reload by itself, is restarted on the new version instead once it is quiet (no turn is cut, the conversation goes on), and so is a session whose reload fails. A session that holds the main checkout, testing there, reloads or restarts only once it has given it back, so what it built there, a browser's signed-in sessions, is not lost. The daemon or a session already on the newest version is left as it is, and when no account got a new version nothing changes. Its log is `~/.local/state/team/update.log`.

## License

GPL-3.0-or-later.
