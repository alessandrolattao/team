# Working with another repository

Read before you read or write anything on another repository, answer its tech lead, or prepare a change that needs another repository's part first. Another repository's issues are its own tech lead's.

## A change that needs another repository's part first: wait, or go for the final state

There are two ways only. **Wait**: the work is not pushed until the other repository has its part, then it is pushed as written. Or, when the user says to **go anyway**: the work is written for the final state, as if the other repository already had its part: no wording about the meantime ("until X lands, do Y"), no follow-up issue to correct the text later, no temporary workaround. Write which of the two in the issue's `## Technical decisions`. Never push a half-truth and plan a second change to correct it once the other repository catches up: every push to the default branch costs a build and a deploy.

## Reading and writing there

- **Read** its issues with `gh issue view|list -R <owner/name>`, and its code with git (`git -C <repo> log`, `show`, `diff`, `grep`): never changed or switched.
- **Write** issues and comments there always with `--repo <owner/name>`, which signs them with this repository so that its daemon wakes its tech lead:
  - an issue with what must become true there: `team open-issue "<title>" <assignee> --repo <owner/name>`. It says what happens, what should happen instead and how to see it again, with a test that shows the problem is real (a reproduction, a command and its output); never an analysis of that repository's code, a cause or a proposed fix, since the technical checks are done by whoever works on that repository;
  - a comment to its tech lead: `team comment <n> "tech lead" --repo <owner/name>` (`--fyi` for news);
  - a comment for the record: `team note <n> --repo <owner/name>`.
- **Never** a `## Technical decisions` comment nor `ready for development` there: its technical analysis is its own tech lead's.
- **Its tech lead's answers.** What its tech lead writes here wakes you the same way, as `tech lead of <owner/name>`: answer it on this repository's issue with `team comment <n> "tech lead of <owner/name>"` (`--fyi` for news), which also leaves that tech lead a line with the link in its inbox, since its daemon does not read this repository.
- **A message for its tech leads that belongs on none of its issues** goes to their inbox: `team tell <owner/name> <question|info> <<'EOF'` … `EOF` (it says when nobody there reads it yet), or to the user.
