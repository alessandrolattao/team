package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	stdio "io"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// hookPayload is a hook's payload: what Claude Code gives it on stdin, the session it comes from and what that
// session is in the team (its role, recorded by team role).
type hookPayload struct {
	text       string
	sid        string
	transcript string
	role       string // tech-lead, dev, review, qa, spike, or empty for a session outside the team
}

var sessionIDChars = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// payloadField is a string field of the payload as the hooks have always read it: the last "<name>": "<value>"
// of the first line that has one, a value without quotes in it.
func payloadField(payload, name string) string {
	re := regexp.MustCompile(`.*"` + regexp.QuoteMeta(name) + `" *: *"([^"]*)".*`)
	for l := range strings.SplitSeq(payload, "\n") {
		if m := re.FindStringSubmatch(l); m != nil {
			return m[1]
		}
	}
	return ""
}

// readPayload reads the hook's payload; ok is false when it comes from no session the team could know.
func readPayload(io run.IO) (hookPayload, bool) {
	p := hookPayload{text: io.ReadAll()}
	p.sid = payloadField(p.text, "session_id")
	if !sessionIDChars.MatchString(p.sid) {
		return p, false
	}
	p.transcript = payloadField(p.text, "transcript_path")
	p.role = fsx.Read(state.File(p.sid, "role"))
	return p, true
}

// payloadRaw is a field of the payload's JSON, a path of keys deep; nil when it has none.
func payloadRaw(payload string, keys ...string) any {
	v, err := ojson.ParseValue([]byte(payload))
	if err != nil {
		return nil
	}
	for _, k := range keys {
		o, ok := v.(*ojson.Object)
		if !ok {
			return nil
		}
		v = o.Get(k)
	}
	return v
}

// payloadValue is a field of the payload's JSON as jq -r '.<keys> // empty' gives it, "" when it has none.
func payloadValue(payload string, keys ...string) string {
	return ojson.Text(orElse(payloadRaw(payload, keys...), nil))
}

// copyTree copies the folder src into dst, as cp -R src/. dst/: what is there already stays, a file of the same
// name is replaced.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, info.Mode().Perm())
	})
}

// hookMigrate is the SessionStart hook run once: it moves what the plugin kept under its old name
// (release-manager) to the team's folders. Planners become tech leads; release managers are gone from the team,
// so their folders are dropped (no revive). Notes and spike reports move; the old inboxes stay where they were,
// for the record.
//
//	team hook migrate   (hook payload on stdin, unused)
func hookMigrate(io run.IO, _ []string) error {
	home := os.Getenv("HOME")
	oldState := filepath.Join(xdg("XDG_STATE_HOME", filepath.Join(home, ".local", "state")), "release-manager")
	oldData := filepath.Join(xdg("XDG_DATA_HOME", filepath.Join(home, ".local", "share")), "release-manager")
	if !fsx.IsDir(oldState) && !fsx.IsDir(oldData) {
		return nil
	}
	teamState, teamData := state.TeamState(), state.TeamData()
	if fsx.Exists(filepath.Join(teamState, "migrated")) {
		return nil
	}
	for _, d := range []string{teamState, teamData} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return io.Fail(1, err.Error())
		}
	}
	lock := filepath.Join(teamState, "migrate.lock")
	if os.Mkdir(lock, 0o755) != nil {
		return nil
	}
	defer func() { _ = os.Remove(lock) }() // gone already is fine
	for _, folder := range fsx.Glob(filepath.Join(oldState, "sessions", "*")) {
		if !fsx.IsDir(folder) || fsx.Read(filepath.Join(folder, "role")) != "planner" {
			continue
		}
		id := filepath.Base(folder)
		if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
			return io.Fail(1, err.Error())
		}
		for _, f := range []string{"cwd", "config", "alive"} {
			if b, err := os.ReadFile(filepath.Join(folder, f)); err == nil && fsx.IsFile(filepath.Join(folder, f)) {
				if err := os.WriteFile(state.File(id, f), b, 0o644); err != nil {
					return io.Fail(1, err.Error())
				}
			}
		}
		if err := os.WriteFile(state.File(id, "role"), []byte("tech-lead\n"), 0o644); err != nil {
			return io.Fail(1, err.Error())
		}
	}
	for _, repo := range fsx.Glob(filepath.Join(oldState, "*")) {
		if !fsx.IsDir(repo) || filepath.Base(repo) == "sessions" {
			continue
		}
		if err := os.MkdirAll(state.RepoDir(filepath.Base(repo)), 0o755); err != nil {
			return io.Fail(1, err.Error())
		}
	}
	if notes := filepath.Join(oldData, "notes"); fsx.IsDir(notes) {
		_ = copyTree(notes, filepath.Join(teamData, "notes")) // as cp -R 2>/dev/null || true: what was copied stays
	}
	if consults := filepath.Join(oldData, "consults"); fsx.IsDir(consults) {
		if err := os.MkdirAll(filepath.Join(teamData, "spikes"), 0o755); err == nil {
			_ = copyTree(consults, filepath.Join(teamData, "spikes")) // as cp -R 2>/dev/null || true
		}
	}
	if err := os.WriteFile(filepath.Join(teamState, "migrated"), []byte(strconv.FormatInt(clock.Unix(), 10)+"\n"), 0o644); err != nil {
		return io.Fail(1, err.Error())
	}
	return nil
}

// xdg is an XDG folder: the variable's value, def when it is unset or empty.
func xdg(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

var bootSeconds = regexp.MustCompile(`sec = ([0-9]*)`)

// bootTime is when the machine started (epoch seconds), "" when it cannot be read.
func bootTime() string {
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		for l := range strings.SplitSeq(string(b), "\n") {
			if f := strings.Fields(l); len(f) > 1 && f[0] == "btime" {
				return f[1]
			}
		}
		return ""
	}
	if m := bootSeconds.FindStringSubmatch(proc.Run("", "sysctl", "-n", "kern.boottime").Stdout); m != nil {
		return m[1]
	}
	return ""
}

// heartbeat is the session's last heartbeat in seconds, 0 when it has none.
func heartbeat(folder string) int64 {
	t, ok := fsx.Digits(fsx.Read(filepath.Join(folder, "alive")))
	if !ok {
		return 0
	}
	return t
}

// hookRevive is the SessionStart hook that, after the machine restarts, resumes the tech leads that were running
// when it went down: the first Claude Code session that starts after a boot does it, any other one exits at
// once. Each comes back with its own skill (/team:tech-lead), on its own account, as if started again; then its
// repository's cycle in the daemon resumes the developers, reviewers and QA agents that died with the machine. "Running when it went
// down": its heartbeat (hooks/sessions.tsx writes it every minute) is from before this boot and within 3 minutes
// of the last heartbeat of that boot. One stopped earlier stays stopped.
//
//	team hook revive   (hook payload on stdin, unused: a tech lead it resumes reads nothing, never that payload)
func hookRevive(io run.IO, _ []string) error {
	sessions := state.SessionsDir()
	if !fsx.IsDir(sessions) {
		return nil
	}
	dir := state.TeamState()
	boot := bootTime()
	bootAt, err := strconv.ParseInt(boot, 10, 64)
	if err != nil {
		return nil
	}
	revived := filepath.Join(dir, "revived")
	if fsx.Read(revived) == boot {
		return nil
	}
	lock := filepath.Join(dir, "revive.lock")
	if os.Mkdir(lock, 0o755) != nil {
		return nil
	}
	defer func() { _ = os.Remove(lock) }() // gone already is fine
	if fsx.Read(revived) == boot {
		return nil
	}
	if err := os.WriteFile(revived, []byte(boot+"\n"), 0o644); err != nil {
		return io.Fail(1, err.Error())
	}
	var folders []string
	last := int64(0)
	for _, folder := range fsx.Glob(filepath.Join(sessions, "*")) {
		if !fsx.IsFile(filepath.Join(folder, "role")) {
			continue
		}
		folders = append(folders, folder)
		if t := heartbeat(folder); t < bootAt && t > last {
			last = t
		}
	}
	if last <= 0 {
		return nil
	}
	// A new session on the account the old one ran on, without this session's own variables.
	clean := proc.Without(os.Environ())
	for _, folder := range folders {
		t := heartbeat(folder)
		if t >= bootAt {
			continue
		}
		if t < last-180 {
			// It was stopped before the machine went down: it stays stopped, and its folder goes.
			_ = os.RemoveAll(folder) // as rm -rf
			continue
		}
		id := filepath.Base(folder)
		cwd := fsx.Read(filepath.Join(folder, "cwd"))
		env := clean
		if config := fsx.Read(filepath.Join(folder, "config")); config != "" {
			env = proc.Set(clean, "CLAUDE_CONFIG_DIR", config)
		}
		if fsx.Read(filepath.Join(folder, "role")) != "tech-lead" || !fsx.IsDir(cwd) {
			continue
		}
		// One the agent list cannot tell about is resumed.
		if list, ok := parseList(proc.Cmd{Env: env}.Claude("agents", "--json").Stdout); ok && repo.RunningIn(list, id) {
			continue
		}
		// Its input is none, as team resume-agents does: the hook's stdin holds the SessionStart payload of the
		// session that runs it, which the tech lead would read as more of its prompt, the skill's arguments.
		proc.Cmd{Dir: cwd, Env: env}.Claude("--bg", "--resume", id, "/team:tech-lead")
	}
	return nil
}

var (
	needsInput  = regexp.MustCompile(`^needs input:[[:space:]]*`)
	blankLine2  = regexp.MustCompile(`^[[:space:]]*$`)
	askingLine  = regexp.MustCompile(`(?i)\?([[:space:]]|$)|se mi dai l.ok|dammi l.ok|dimmi |fammi sapere|(aspetto|attendo) (te|il tuo|la tua|una risposta|conferma|istruzioni)|vuoi che|posso procedere|confermi|let me know|tell me |should i |do you want|waiting for (you|your)|your call|(^|[^a-z])ok to `)
	markdownMk  = regexp.MustCompile("[`*_#>]")
	markdownURL = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	teamComment = regexp.MustCompile(`\bteam comment\b`)
)

// questionOf is what a turn's last message asks in the session's own chat: its last "needs input:" line, else
// its last line when that asks (a question mark, a request for a go-ahead); "" when it asks nothing.
func questionOf(text string) string {
	question := ""
	lines := strings.Split(text, "\n")
	for _, l := range lines {
		if loc := needsInput.FindStringIndex(l); loc != nil {
			question = l[loc[1]:]
		}
	}
	if question != "" {
		return question
	}
	last := ""
	for _, l := range lines {
		if !blankLine2.MatchString(l) {
			last = l
		}
	}
	if askingLine.MatchString(last) {
		return last
	}
	return ""
}

// askedOnGitHub tells whether the session's turn asked on GitHub (team comment) since the user's last message,
// from the last 300 lines of its conversation.
func askedOnGitHub(transcript string) bool {
	b, err := os.ReadFile(transcript)
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) > 300 {
		lines = lines[len(lines)-300:]
	}
	dec := json.NewDecoder(strings.NewReader(strings.Join(lines, "\n")))
	var rows []map[string]any
	for {
		var v any
		if err := dec.Decode(&v); errors.Is(err, stdio.EOF) {
			break
		} else if err != nil {
			return false // as jq failing on it: asked nothing here
		}
		o, ok := v.(map[string]any)
		if !ok {
			return false
		}
		if o["type"] == "user" || o["type"] == "assistant" {
			rows = append(rows, o)
		}
	}
	start := -1
	for k, row := range rows {
		if row["type"] != "user" || row["isMeta"] != nil && row["isMeta"] != false {
			continue
		}
		msg, _ := row["message"].(map[string]any)
		switch content := msg["content"].(type) {
		case string:
			start = k
		case []any:
			for _, c := range content {
				if part, ok := c.(map[string]any); ok && part["type"] == "text" {
					start = k
					break
				}
			}
		}
	}
	for _, row := range rows[start+1:] {
		if row["type"] != "assistant" {
			continue
		}
		msg, _ := row["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, c := range content {
			part, ok := c.(map[string]any)
			if !ok || part["type"] != "tool_use" || part["name"] != "Bash" {
				continue
			}
			input, _ := part["input"].(map[string]any)
			if command, ok := input["command"].(string); ok && teamComment.MatchString(command) {
				return true
			}
		}
	}
	return false
}

// hookAsks is the Stop hook: a team session ended its turn asking something in its own chat (a "needs input:"
// line, a last line that asks, or a request for a go-ahead written without a question mark).
//   - a tech lead asks the user, who talks to it: its state becomes "waits on you" (yellow);
//   - a developer, reviewer or QA agent asks in a chat nobody reads (the user talks only with the tech leads):
//     the question is recorded, its state becomes "waits on others", and the daemon turns it into a comment
//     to the repository's tech lead.
//
// A turn that asked on GitHub (team comment) or that asks nothing changes nothing here.
//
//	team hook asks   (hook payload on stdin)
func hookAsks(io run.IO, _ []string) error {
	p, ok := readPayload(io)
	if !ok {
		return nil
	}
	switch p.role {
	case "tech-lead", "dev", "review", "qa":
	default:
		return nil
	}
	record := state.File(p.sid, "asked")
	_ = os.Remove(record)           // none is fine
	_ = os.Remove(record + ".told") // none is fine
	text := strings.TrimRight(payloadValue(p.text, "last_assistant_message"), "\n")
	if text == "" {
		return nil
	}
	question := questionOf(text)
	if question == "" {
		return nil
	}
	short := markdownURL.ReplaceAllString(markdownMk.ReplaceAllString(strings.ReplaceAll(question, "\n", " "), ""), "$1")
	// Asked on GitHub in this very turn: the comment already says it, and team comment set the state.
	if p.transcript != "" && fsx.IsFile(p.transcript) && askedOnGitHub(p.transcript) {
		return nil
	}
	if p.role == "tech-lead" {
		state.Set(p.sid, "you", short)
		// Asked in its own chat: the user answers it there, not on GitHub.
		state.StatusSet(p.sid, func(o *ojson.Object) { o.Del("asked_on") })
		return nil
	}
	// An agent never waits on the user: the daemon hands the question to the tech lead at once.
	state.Set(p.sid, "others", "asks the tech lead: "+short)
	_ = os.Remove(record + ".told") // none is fine
	issue := fieldOf(state.Status(p.sid), "issue")
	if err := state.Want(p.sid, "asked", strconv.FormatInt(clock.Unix(), 10)+"\n"+short+"\n"+issue+"\n"+short); err != nil {
		return io.Fail(1, err.Error())
	}
	return nil
}

// hookSessionBlocked is what a team session stopped on a permission prompt runs, which in a background session
// waits in silence:
//
//	team hook session-blocked ask   PermissionRequest: a tech lead waits on the user (yellow); an agent is stuck
//	                                (red), since only the tech lead waits on the user: the permission belongs in
//	                                the settings. Either way it says what it asks, and Claude Code's own
//	                                notification tells the user
//	team hook session-blocked go    PostToolUse: the session went on, it works again
//
// It never answers the prompt itself.
func hookSessionBlocked(io run.IO, args []string) error {
	mode := arg(args, 0)
	if mode == "" {
		return io.Fail(2, "team hook session-blocked: ask or go")
	}
	p, ok := readPayload(io)
	if !ok || p.role == "" {
		return nil
	}
	record := state.File(p.sid, "blocked")
	if mode == "go" {
		if !fsx.IsFile(record) {
			return nil
		}
		_ = os.Remove(record) // gone already is fine
		state.Set(p.sid, "working", "going on after the permission")
		return nil
	}
	tool := payloadValue(p.text, "tool_name")
	var asked any
	for _, key := range []string{"command", "file_path", "url"} {
		if asked = orElse(payloadRaw(p.text, "tool_input", key), nil); asked != nil {
			break
		}
	}
	what, _, _ := strings.Cut(ojson.Text(asked), "\n")
	if what == "" {
		what = tool
	}
	if err := state.Want(p.sid, "blocked", strconv.FormatInt(clock.Unix(), 10)); err != nil {
		return io.Fail(1, err.Error())
	}
	// The tool alone, for the comment the dispatcher writes to the tech lead (causeOf).
	if err := state.Want(p.sid, "permission", tool); err != nil {
		return io.Fail(1, err.Error())
	}
	if p.role == "tech-lead" {
		state.Set(p.sid, "you", "permission: "+what)
	} else {
		state.Set(p.sid, "stuck", permissionWait+what)
	}
	return nil
}

// roleFiles names a brief of the plugin's folder and the rules every brief shares, which its launch put in it
// (brief): what an agent but the tech lead reads again after a compaction, a restart or a reload in place.
func roleFiles(plugin, brief string) string {
	return filepath.Join(plugin, "briefs", brief) + " and " + filepath.Join(plugin, "briefs", "common.md")
}

// permissionWait starts the stuck detail of an agent stopped on a permission prompt, what it asks after it.
const permissionWait = "waits for a permission: "

// hookCompacted is the SessionStart hook of a compaction, Claude Code's own (automatic, or /compact) and the
// hooks module's ($.session.compact(), on an agent whose turn ended on the context limit): it points a team
// session back to its role file in the plugin's folder, the tech lead's skill or the brief the others were
// launched with, with the rules every brief shares (briefs/common.md), as the reload after an update does, and
// names each placeholder of that brief with the value its launch filled it with, as the session's folder records
// them (keepFill). The tech lead's skill has none: its pointer names the file only. A session outside the team
// gets nothing. What it prints is the hook's additionalContext, a pointer, never the file itself.
//
//	team hook compacted <plugin folder>   (hook payload on stdin)
func hookCompacted(io run.IO, args []string) error {
	plugin := arg(args, 0)
	if plugin == "" {
		return io.Fail(2, "team hook compacted: the plugin's folder")
	}
	p, ok := readPayload(io)
	if !ok {
		return nil
	}
	var text string
	switch p.role {
	case "tech-lead":
		text = "read " + filepath.Join(plugin, "skills", "tech-lead", "SKILL.md") + " again now, whole, and follow it from here on"
	case "review":
		text = "read " + roleFiles(plugin, "reviewer.md") + " again now, whole, and follow them from here on"
	case "dev", "qa", "spike":
		text = "read " + roleFiles(plugin, p.role+".md") + " again now, whole, and follow them from here on"
	default:
		return nil
	}
	text = "Your context was compacted: " + text
	if filled, err := ojson.Parse([]byte(fsx.Read(state.File(p.sid, "placeholders")))); err == nil && len(filled.Keys()) > 0 {
		values := make([]string, 0, len(filled.Keys()))
		for _, k := range filled.Keys() {
			values = append(values, "{{"+k+"}} is "+filled.String(k))
		}
		text += " (their {{...}} placeholders stand for these values: " + strings.Join(values, "; ") + ")"
	}
	text += ". Then go on from where you were."
	specific := ojson.New()
	specific.Set("hookEventName", "SessionStart")
	specific.Set("additionalContext", text)
	out := ojson.New()
	out.Set("hookSpecificOutput", specific)
	io.Println(string(ojson.Marshal(out)))
	return nil
}
