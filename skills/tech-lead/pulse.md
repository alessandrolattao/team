# Recurring checks with Pulse

Read when the user asks for something to be checked again and again.

Set it up with the `pulse` skill as it says, and make its result come back to this repository's tech leads with a callback (`--callback "<command>"`), not with a last step of its method. After every run Pulse itself runs the command, which leaves the outcome in the tech leads' inbox:

```sh
cd "<this repository's main checkout>" && printf '%s\n' "$PULSE_OUTCOME: $PULSE_SUMMARY" | team tell <owner/name> info --from "Pulse · $PULSE_CHECK"
```

The `pulse` skill saves a callback only with the user's yes to its exact command: show the user the command, filled in, and save it after their yes. A callback that fails shows only in `pulse log`, with its exit status and output.

A check you set up for a piece of work (a batch of issues, a deploy, a push, new reports while the user is away) gets its end with `--until "<when that work is over>"`, so it switches itself off. A check the user asked to keep, with no end, has none.
