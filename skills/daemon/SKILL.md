---
name: daemon
description: "Starts, stops or shows the team's daemon on this machine, which serves every repository here: it keeps the machine in the team's cluster, runs the scheduler that places the ready issues, and wakes the sessions with their comments. Use to start it again after a stop, to stop it, or to check it."
argument-hint: "[start|stop|status]"
disable-model-invocation: true
---

!`team daemon "$ARGUMENTS"`

Tell the user, in one line, what the line above says. There is nothing else to do: the daemon runs on its own, as a user service, also after this session ends and after a restart of the machine, until it is stopped.
