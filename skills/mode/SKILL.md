---
name: mode
description: "Shows and chooses how the issues of the repository you are in reach its default branch, on this machine: Trunk-based with short-lived branches (pushed straight to it, no pull request) or GitHub Flow (through a pull request, merged once its checks pass). The tech lead adds the label pr to the issues it prepares following this choice. Use from the repository's checkout, to see the current choice or to change it."
argument-hint: "[trunk|pr]"
disable-model-invocation: true
---

!`sh "${CLAUDE_PLUGIN_ROOT}/scripts/mode.sh" "$ARGUMENTS"`

When the lines above offer the two options, tell the user the repository's mode as the first line says it, then ask which of the two they want with the AskUserQuestion tool: one question, each option with its name as label and the rest of its line as description, the current one first and marked. Record the answer, `trunk` or `pr`, with `sh "${CLAUDE_PLUGIN_ROOT}/scripts/mode.sh" trunk|pr`, unless it is the current one, and say in one line what it says. When the line above is the choice just recorded or an error, tell the user what it says: there is nothing else to do.

It is the default for the issues prepared from now on: it adds nothing to the issues that already exist, whose label `pr` the tech lead changes when the user asks.
