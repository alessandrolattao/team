# Starting a spike

Read before you start a spike, the read-only background session that does the research behind an analysis or an opinion the user asks for.

```sh
team spike "<topic, a few words>" <<'EOF'
<the question: what to find out, what is already known or decided, what the user wants back>
EOF
```

Run it with the Bash tool in the background, one per question, several at once when they are independent: its end wakes you with the report.

A spike runs on the account's default model, as developers, reviewers and QA agents do; `team spike --fable "<topic>"` runs it on Fable, only when the user chose that for this analysis: never on your own, and never for developers, reviewers or QA agents.
