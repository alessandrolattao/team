package cluster

import "strings"

// The workspace trust: Claude Code starts a session in a repository only once the account it runs on trusts the
// repository's main checkout, keyed on that checkout's root. The plugin never grants it: a machine without it on
// a repository lists the repository in its presence (Presence.Untrusted) and gets none of its issues, and the
// user gives it once, with the command TrustCommand says.

// CheckoutRoot is the main checkout a machine starts a developer of a repository in: its own checkout of it there
// (own, "" when it has none) when the repository's tech lead is registered there (techLead) or no path of it is
// known (known, ""), else its known path.
func CheckoutRoot(own string, techLead bool, known string) string {
	if own != "" && (techLead || known == "") {
		return own
	}
	return known
}

// TrustCommand is the one line that gives the account a (nil or the default one: Claude Code's default, with no
// CLAUDE_CONFIG_DIR) the workspace trust on a repository (<owner>/<name>) whose main checkout is root, to run on
// the machine without it: it clones the repository there over SSH when it is not there, and starts Claude Code
// there on that account, where the user accepts the trust dialog and exits. Each value is quoted as shellWord
// says; the account's folder keeps a leading ~/ outside the quotes, for the shell to make it the home.
func TrustCommand(repo, root string, a *Account) string {
	env := ""
	if a != nil && !a.Default && a.Folder != "" {
		folder := shellWord(a.Folder)
		if rest, ok := strings.CutPrefix(a.Folder, "~/"); ok {
			folder = "~/" + shellWord(rest)
		}
		env = "CLAUDE_CONFIG_DIR=" + folder + " "
	}
	dir := shellWord(root)
	return "[ -d " + dir + " ] || git clone git@github.com:" + shellWord(repo) + ".git " + dir + "; cd " + dir + " && " + env + "claude"
}

// shellWord is a value as one word of a POSIX shell: as it is when it holds only characters of A-Za-z0-9._/~-,
// else in single quotes, each single quote of it closing the quotes, escaped, and opening them again.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._/~-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
