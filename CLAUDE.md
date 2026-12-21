# Developing the team plugin

Instructions for the developers of this repository.

This plugin does process and coordination, not security: protection is Claude Code's job (its permission modes, auto mode), so the plugin adds no hook or check meant to protect. One exception, the network layer of the cluster (`team daemon`): its members list (the machines' peer IDs on a secret gist of the user's) and its LAN-only rule (a daemon lets in only those peers, from an address of its own LAN) are that layer's own protection.

## Before pushing

The versioned pre-push hook, `.githooks/pre-push`, runs these from the checkout's root before every push that brings commits, and any failure stops the push; a push that brings none the remote lacks (one that only deletes remote refs, or a tag on a commit the remote has already) runs none. Once per clone, `git config core.hooksPath .githooks` enables it for the main checkout and every worktree.

- `go vet ./...`;
- `go test ./...`: the Go unit tests of the `team` command (`internal/...`), the timing of its waits on a fake clock among them;
- `golangci-lint run`: the linters of `.golangci.yml` find nothing on the whole module; a finding is fixed, never excluded by path or silenced without a reason on the line;
- `sh tests/e2e.sh`: the `team` commands, the daemon and its cluster (three daemons on one host), `/team:update`, `install.sh` and the hooks end to end, with `gh`, `claude`, `clessidra`, `systemctl` and `launchctl` stubbed, a local git repository and every state folder in a temporary folder it removes when it ends; it builds `team` once, into that folder, first on `PATH`;
- `claude plugin test .`: the hooks module's tests, `hooks/*.test.tsx`;
- `claude plugin validate .`.

A developer never runs `tests/e2e.sh` itself, not even to try an end-to-end section it wrote, since the suite cannot run a part: it runs the unit tests and the lint its change needs, then `team push`, and the pre-push hook runs the whole suite once; a run before the push doubles the wait.

When the hooks module changes, run its type-check yourself before pushing, as the plugin-authoring skill says: `tsc -p .` once the engine has laid its types in `.claude-plugin/types/`; otherwise with the `tsconfig.json` the skill's `claude-code.d.ts` gives in its header, kept outside the checkout, its `include` naming that file, `hooks` and `types`.

`tests/e2e.sh` prints its failures and ends with `passed=<n> failed=<n>`, exiting non-zero when any fails. The only workflow is the release's, on tags (see Releases): the checks of every other push run on the developer's machine.

## Tests go with the change

- A change to the `team` command or the hooks gets its checks: end to end in `tests/e2e.sh`, and Go unit tests beside the code it changes for what an end-to-end run cannot reach (an order, a parser, a wait's timing).
- A change to the hooks module gets its tests in `hooks/*.test.tsx`.

## Versioning

Except the push a release rides on (see Releases), a push never changes `version` in `.claude-plugin/plugin.json`, nor `.claude-plugin/marketplace.json`, and its commit messages carry no version. `team push` lands an issue's branch on `main` as one commit: no pull request. A branch is never rewritten: `main` comes into it only with a merge, pushed with a plain `git push`, never a rebase or a forced push.

## Releases

For the tech lead and the developers of this repository.

- The user decides when to release, with the tech lead. The tech lead proposes the number (patch for fixes only, minor when something new is in) with the list of what was pushed since the last `v*` tag.
- A release has no issue of its own: on the user's yes, it rides on the push of one issue of the batch, which the tech lead names and blocks (`team block`) by the other issues of the batch, so it is pushed last. The tech lead writes it and the version in that issue's `## Technical decisions`.
- That issue's developer commits the version: `version` in `.claude-plugin/plugin.json` set to `<version>`, and the marketplace's plugin entry in `.claude-plugin/marketplace.json` set to `"source": { "source": "github", "repo": "alessandrolattao/team", "ref": "v<version>" }`.
- The release's push is `team push <issue> --tag v<version>`: it lands the branch on the default branch as one commit, tags that commit `v<version>` and pushes the tag only once the default branch took it, so the tag's run never starts for a push the remote refused; when the tag's push fails, it says so with the command that pushes it.
- The tag's push starts the release's workflow, `.github/workflows/release.yml`. Before any check, the tag must be `v` + `version` of `.claude-plugin/plugin.json` and the marketplace's plugin entry must name it; then it runs the checks of "Before pushing", and only when all of them pass it builds `team` for the four platforms (`linux` and `darwin`, `amd64` and `arm64`) with their checksums, which `install.sh` checks, creates the GitHub release with them attached, the subjects of the commits since the previous `v*` tag as its notes, and checks on its runner that `install.sh <version>` installs it and `team version` prints the version. `install.sh` installs from that release: a plugin whose release has no binaries cannot install its `team`.
- The developer follows the tag's run with `team main-ci <sha> --wait`, the commit `team push` pushed, and closes the issue once it is GREEN: the release is published and installs.
- Until the first release the marketplace keeps `"source": "./"`; the first release switches it to the tag.
- The board's update check reads `version` on the default branch, which changes only with a release.

## The repository is public

No project, company or person name, and no path of a user's machine, in code, tests, docs, issues or commit messages.
