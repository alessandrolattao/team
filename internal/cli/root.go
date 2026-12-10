// Package cli is the team command: one subcommand per step of the team's flow, with the arguments, options,
// output, exit codes and state files the plugin's scripts had.
package cli

import (
	"errors"
	"os"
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
// anywhere among the arguments where its script took them so, and answers a wrong one with its own usage line.
func command(use, short string, f fn) *cobra.Command {
	return &cobra.Command{
		Use:                use,
		Short:              short,
		DisableFlagParsing: true,
		SilenceErrors:      true,
		SilenceUsage:       true,
		RunE: func(_ *cobra.Command, args []string) error {
			return f(run.Std(), args)
		},
	}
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
	root.AddCommand(
		command("version", "Prints the binary's version (dev for a build from source)", func(io run.IO, _ []string) error {
			io.Println(Version)
			return nil
		}),
		command("accounts", "The accounts file, and whether each account is ready on this machine", accountsCmd),
		command("agents", "The agents of every machine of the cluster, with their state and stage", agentsList),
		command("automode", "The auto mode rules that let the developers push and merge", automode),
		command("block", "Adds or removes a blocked-by relationship between two issues", block),
		command("checkout-scheduler", "The main checkout's lock and queue", checkoutScheduler),
		command("claim", "Which machine works on an issue", claim),
		command("cluster", "The cluster of the team's machines: list, pause, resume, remove", clusterCmd),
		command("comment", "Writes a comment to a session, on an issue or a pull request", comment),
		command("daemon", "The team's daemon on this machine, and its service: start, stop, status", daemon),
		command("dispatch", "One cycle of a repository on this machine, which the daemon runs", dispatch),
		command("done", "Ends this session's work", done),
		command("inbox", "The messages other repositories left for this repository's tech leads", inbox),
		command("issue-status", "Sets an issue's own status, and its cards' on the project boards", issueStatus),
		command("main-ci", "Follows the CI and deploy runs of a push or a merge", mainCI),
		command("mentions", "The comments written to this tech lead not answered yet", mentions),
		command("messages", "The history of the team's messages, or the live stream with -f", messages),
		command("memory", "The accounts' memory sync on this machine: status", memoryCmd),
		command("merge", "Merges the pull request of an issue with the label pr", merge),
		command("mode", "How the issues of this repository reach its default branch", mode),
		command("note", "A comment for the record, signed", note),
		command("open-issue", "Opens an issue in a repository's backlog", openIssue),
		command("project", "The project boards of the repository and their Status field", project),
		command("push", "Pushes an issue's work to the default branch", push),
		command("qa", "QA of an issue with the label qa", qa),
		command("queue", "The open issues assigned to you, best first", queue),
		command("ready", "Marks an issue ready for development, or takes it back", ready),
		command("report", "Reports a problem of the team plugin itself", report),
		command("resume-agents", "Resumes the agents whose session died", resumeAgents),
		command("review", "The code review of an issue with the label review", review),
		command("role", "Records what a session is in the team and gives it its name", role),
		command("set-fields", "Sets the issue fields Priority and Effort of an issue", setFields),
		command("setup", "Sets this machine up for the cluster: its firewall and its accounts", setup),
		command("spike", "Starts a spike and waits for its report", spike),
		command("stage", "Sets this session's stage, the step of its issue's work", stage),
		command("start-dev", "Has the scheduler start the developer of an issue", startDev),
		command("start-qa", "Starts the QA agent of an issue", startQA),
		command("start-review", "Starts the reviewer of an issue", startReview),
		command("status", "Sets this session's state", status),
		command("tell", "Leaves a message for another repository's tech leads", tell),
		command("update", "Updates the team plugin on this machine", update),
		hookCommand(),
	)
	return root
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
		command("session-blocked", "PermissionRequest (ask) and PostToolUse (go): a session stopped on a permission prompt", hookSessionBlocked),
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
