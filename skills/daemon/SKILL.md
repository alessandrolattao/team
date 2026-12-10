---
name: daemon
description: "Starts, stops or shows the team's daemon on this machine, for every repository: this machine in the cluster of the team's machines, the scheduler that places the ready issues on them, and each repository's cycle here (the comments to the sessions, the board's summary). A user service runs it, at login and with no Claude Code session open; a tech lead on this machine keeps it running, and one stopped here stays stopped until started again."
argument-hint: "[start|stop|status]"
disable-model-invocation: true
---

!`team daemon "$ARGUMENTS"`

Tell the user, in one line, what the line above says. There is nothing else to do: the daemon runs on its own, as a user service, also after this session ends and after a restart of the machine, until it is stopped.
