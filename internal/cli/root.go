// Package cli is the team command: one subcommand per step of the team's flow, with the arguments, options,
// output, exit codes and state files the plugin's scripts had.
package cli

import (
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alessandrolattao/team/internal/run"
)

// Version is the binary's version, set when it is built (-ldflags "-X main.version=<v>"), "dev" for a build from
// source.
var Version = "dev"

// fn is what a command does: it reads its arguments as its script did, and returns run.Exit for a status of its
// own.
type fn func(io run.IO, args []string) error

// command is one subcommand. Its arguments reach fn as they were given: each command reads its options itself,
// anywhere among the arguments where its script took them so, and answers a wrong one with its own usage line,
// which use carries too, after the command's name. --help or -h among them prints the command's help and runs
// nothing: cobra leaves the help flag to a command that parses its own arguments (DisableFlagParsing).
func command(use, short string, f fn) *cobra.Command {
	return &cobra.Command{
		Use:                   use,
		Short:                 short,
		DisableFlagParsing:    true,
		DisableFlagsInUseLine: true,
		SilenceErrors:         true,
		SilenceUsage:          true,
		RunE: func(c *cobra.Command, args []string) error {
			if helpAsked(args) {
				return c.Help()
			}
			return f(run.Std(), args)
		},
	}
}

// helpAsked tells whether the arguments ask for the command's help: --help or -h among them.
func helpAsked(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return a == "--help" || a == "-h" })
}

// The groups of team --help, in their order. Every command it lists is in one; the hidden ones, which only the
// daemon, the hooks and other team commands run, are in none.
var groups = []*cobra.Group{
	{ID: "talking", Title: "Talking: messages between the sessions and to the plugin"},
	{ID: "planning", Title: "Planning: the tech lead's issues and the repository's settings"},
	{ID: "issue", Title: "An issue's work: developers, reviewers, QA agents"},
	{ID: "sessions", Title: "Sessions: who works on what"},
	{ID: "machines", Title: "Machines and the plugin"},
}

// in puts the commands in the group of team --help with that id.
func in(group string, cmds ...*cobra.Command) []*cobra.Command {
	for _, c := range cmds {
		c.GroupID = group
	}
	return cmds
}

// hidden leaves the commands out of team --help: they still run.
func hidden(cmds ...*cobra.Command) []*cobra.Command {
	for _, c := range cmds {
		c.Hidden = true
	}
	return cmds
}

// Root is the team command with all its subcommands.
func Root() *cobra.Command {
	root := &cobra.Command{
		Use:           "team",
		Short:         "The team plugin's commands: a development team of Claude Code sessions for one repository",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddGroup(groups...)
	root.SetHelpCommandGroupID("machines")
	root.AddCommand(in("talking",
		command(`comment <issue-or-pr> <you|"tech lead"|dev|review|qa|"dev #<n>"|"review #<n>"|"qa #<n>"|"tech lead of <owner/name>"> [--fyi] [--repo <owner/name>] [--attach '<file>#<alt text>']... <<'EOF' ... EOF`,
			"Writes a comment to a session, on an issue or a pull request", comment),
		command("note <issue-or-pr> [--repo <owner/name>] [--close | --reply-to <id>] [--attach '<file>#<alt text>']... <<'EOF' ... EOF", "A comment for the record, signed", note),
		command(`tell <owner/name> <question|info> [--from "<sender>"] <<'EOF' ... EOF`, "Leaves a message for another repository's tech leads", tell),
		command("inbox read", "The messages other repositories left for this repository's tech leads", inbox),
		command("mentions [<days>]", "The comments written to this tech lead not answered yet", mentions),
		command(strings.TrimPrefix(messagesUsage, "usage: team "), "The history of the team's messages, or the live stream with -f", messages),
		command(`report "<title: what went wrong, in English>" <<'EOF' ... EOF`, "Reports a problem of the team plugin itself", report),
	)...)
	root.AddCommand(in("planning",
		command(`open-issue "<title>" <assignee login or @me> [--repo <owner/name>] <<'EOF' ... EOF`, "Opens an issue in a repository's backlog", openIssue),
		command("ready [--remove] <issue-number>", "Marks an issue ready for development, or takes it back", ready),
		command("block [--remove] <issue> <blocking-issue>", "Adds or removes a blocked-by relationship between two issues", block),
		command("set-fields <issue-number> <Urgent|High|Medium|Low> <High|Medium|Low>", "Sets the issue fields Priority and Effort of an issue", setFields),
		command("queue", "The open issues assigned to you, best first", queue),
		command(`spike [--fable] "<topic>" [minutes] <<'EOF' ... EOF | --wait <id> <report> [minutes]`, "Starts a spike and waits for its report", spike),
		command(`project <issue> "<status>" | check | asked <project number> yes|no | add-status <project number> "<status>"`,
			"The project boards of the repository and their Status field", project),
	)...)
	root.AddCommand(in("issue",
		command("issue-status <issue> todo|in_progress|in_review", "Sets an issue's own status, and its cards' on the project boards", issueStatus),
		command("stage in progress|testing|code review|QA|pushing|CI", "Sets this session's stage, the step of its issue's work", stage),
		command("checkout-scheduler checkout-request [--as-is] --minutes N | checkout-release | checkout-status | checkout-schedule",
			"The main checkout's lock and queue: checkout-release gives it back, or leaves the queue", checkoutScheduler),
		reviewCommand(),
		command("qa needed|request|pass|fail <issue>", "QA of an issue with the label qa", qa),
		command("push <issue> [--tag <name>] [--message <subject>]", "Lands an issue's branch on the default branch as one commit, keeping its commits' messages; --message replaces the subject only", push),
		command("merge <pr> [--merge|--rebase|--squash] [--tag <name>]", "Merges the pull request of an issue with the label pr", merge),
		command("main-ci <sha>|<pr> [--wait]", "Follows the CI and deploy runs of a push or a merge", mainCI),
	)...)
	root.AddCommand(in("sessions",
		command("start-dev <issue> [--on <machine>]", "Has the scheduler start the developer of an issue", startDev),
		command("agents", "The agents of every machine of the cluster, with their state and stage", agentsList),
		command(`claim take|who <issue> | release <issue> "<why>"`, "Which machine works on an issue", claim),
		command(`status working "<what you are doing>" [--for <minutes>] | waiting "<who or what you wait for>"`, "Sets this session's state", status),
		command(`done "<how it ended, one line>"`, "Ends this session's work", done),
		command(`role <session-id> tech-lead | dev|review|qa <issue> [<branch> [<started>]] | spike "<topic>"`,
			"Records what a session is in the team and gives it its name", role),
	)...)
	root.AddCommand(in("machines",
		command("cluster list | pause [<machine>] | resume [<machine>] | remove <machine>", "The cluster of the team's machines: list, pause, resume, remove", clusterCmd),
		command("daemon [start|stop|status]", "The team's daemon on this machine, and its service: start, stop, status", daemon),
		command("accounts", "The accounts file, and whether each account is ready on this machine", accountsCmd),
		command("memory status", "The accounts' memory sync on this machine: status", memoryCmd),
		command("setup", "Sets this machine up for the cluster: its firewall, lingering, OOM policy and gh's token (Linux), its accounts and their auto mode rules", setup),
		command("update [start|run|restart <session id>]", "Updates the team plugin on this machine", update),
		command("version", "Prints the binary's version (dev for a build from source)", func(io run.IO, _ []string) error {
			io.Println(Version)
			return nil
		}),
	)...)
	root.AddCommand(hidden(
		command("dispatch [--comments | --starts]", "One cycle of a repository on this machine, which the daemon runs", dispatch),
		command("resume-agents", "Resumes the agents whose session died", resumeAgents),
		command("start-review <issue>", "Starts the reviewer of an issue", startReview),
		command("start-qa <issue>", "Starts the QA agent of an issue", startQA),
		hookCommand(),
	)...)
	return root
}

// reviewCommand is `team review`: its subcommands, each with a help that says what it does, run review; given
// with none of them, review answers with its usage line.
func reviewCommand() *cobra.Command {
	c := command(`review needed|request <issue> | pass <issue> "<what the reviewer checked>" | fail <issue> "<what blocks>"`,
		"The code review of an issue with the label review", review)
	sub := func(use, short string) *cobra.Command {
		action, _, _ := strings.Cut(use, " ")
		return command(use, short, func(io run.IO, args []string) error {
			return review(io, append([]string{action}, args...))
		})
	}
	c.AddCommand(
		sub("needed <issue>", "Prints yes when the issue carries the label review, no otherwise"),
		sub("request <issue>", "The developer: asks for a code review of its pushed head, and the plugin starts a reviewer on it"),
		sub(`pass <issue> "<what the reviewer checked>"`, "The reviewer: records the pass for the head it reviews, the one team push and team merge need"),
		sub(`fail <issue> "<what blocks>"`, "The reviewer: records the fail for the head it reviews, in place of a pass recorded for it, so team push and team merge refuse that head"),
	)
	return c
}

// hookCommand is `team hook <name>`: what the plugin's hooks run.
func hookCommand() *cobra.Command {
	h := &cobra.Command{
		Use:           "hook",
		Short:         "What the plugin's hooks run",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	h.AddCommand(
		command("migrate", "SessionStart: moves the plugin's state of its old name to the team's folders", hookMigrate),
		command("revive", "SessionStart: resumes the tech leads that were running when the machine went down", hookRevive),
		command("asks", "Stop: a team session ended its turn asking something in its own chat", hookAsks),
		command("session-blocked ask|go", "PermissionRequest (ask) and PostToolUse (go): a session stopped on a permission prompt", hookSessionBlocked),
		command("compacted <plugin folder>", "SessionStart (compact): points a team session back to its role file after a compaction", hookCompacted),
	)
	return h
}

// Execute runs the team command with this process's arguments and returns its exit status.
func Execute() int {
	root := Root()
	if err := root.Execute(); err != nil {
		if _, ok := errors.AsType[run.Exit](err); !ok {
			_, _ = os.Stderr.WriteString("team: " + err.Error() + "\n") // the status says it failed either way
			if strings.HasPrefix(err.Error(), "unknown command") {
				return 2
			}
		}
		return run.Code(err)
	}
	return 0
}

// need is the argument at i, the way ${n:?<what>} took it: missing or empty, it says what is needed and the
// command ends with status 2.
func need(io run.IO, prog string, args []string, i int, what string) (string, error) {
	if i < len(args) && args[i] != "" {
		return args[i], nil
	}
	return "", io.Fail(2, prog+": "+what)
}

// arg is the argument at i, "" when there is none.
func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

// session is this session's id (CLAUDE_CODE_SESSION_ID), "" outside a session.
func session() string { return os.Getenv("CLAUDE_CODE_SESSION_ID") }

// oneLine is the text with its newlines turned into spaces, as tr '\n' ' '.
func oneLine(s string) string { return strings.ReplaceAll(s, "\n", " ") }
