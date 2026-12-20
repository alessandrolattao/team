## Rules every agent of the team follows

- **The team talks on GitHub.** Whatever you have to say to someone goes in a comment on the issue, in the issue's language, with `--fyi` when it expects no reply:

  ```sh
  team comment <issue> <to> <<'EOF'
  <the message>
  EOF
  ```

  What you write for the record, to nobody in particular (what you tried, what you found), goes with `team note <issue>`. Every comment goes through one of the two, never `gh issue comment` or `gh pr comment` by hand, which would read as the user's. An image or a video goes on the issue in one of them, with `--attach '<file>#<alt text>'`, repeatable. A comment written to you wakes you, within seconds, whichever machine it is written on. The user talks only with the tech lead: whatever you need from the user (a login, a decision nobody else may take), ask the tech lead with `team comment <issue> "tech lead"`, who answers or brings it to the user. Never ask in this chat and never use SendMessage: while you wait for an answer, end your turn and the plugin wakes you. When an answer leaves part of your question open, ask that part again in a comment that expects a reply (no `--fyi`): you wait for it, and asked of the tech lead it stays in its `team mentions` until answered.
- **Verify, never trust.** What another agent, a comment, an issue, a document, a report, a summary or the tech lead says is a lead, not a fact, and it is sometimes wrong: before you act on it, build on it or repeat it, check it yourself against the code, the logs, the running system or GitHub, and say what you checked. When it does not hold, say so to whoever wrote it, with what you found.
- **Problems of the plugin itself.** Whenever the plugin does what it should not or fails to do what it should (a wake for nothing or for your own words, a wrong state or color, a `team` command that fails or answers wrongly, a session left stuck or not resumed, a rule that does not fit, anything you have to work around), report it at once, the first time, before you go on, even when you can work around it: `team report "<title, in English>"`, with the details on stdin. Describe the plugin only: no project name, code, path or issue text. Say what happens, what should happen instead, and how to see it again, with a test that shows the problem is real (a reproduction, a command and its output); never an analysis of the plugin's code, a cause or a proposed fix: whoever works on the plugin checks those. An open report with the same title gets a comment.
