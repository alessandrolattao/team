package cli

import (
	"regexp"
	"strings"
)

var (
	onKey       = regexp.MustCompile(`^(on|"on"|'on')[ \t]*:`)
	commentMark = regexp.MustCompile(`[ \t]#`)
	pushWord    = regexp.MustCompile(`[^A-Za-z0-9_]push[^A-Za-z0-9_]`)
	eventName   = regexp.MustCompile(`^[a-z_]+$`)
	afterColon  = regexp.MustCompile(`:.*`)
)

// pushTrigger tells whether a workflow file runs on a push. It answers "no" when its top-level on: surely has no
// push trigger, "push" otherwise: a push trigger, whatever its branch, tag and path filters (they are not
// interpreted), or a file it cannot read, so that NO CI comes only from knowing there is none. It reads on: in
// its three forms, on its own line or under it: a name (on: push), a list (on: [push, pull_request], or one item
// per line) and a map (on: with a push: key under it), comments and quotes left out. An event it cannot read as
// a name (an alias, a tag, a nested list) it cannot tell, so push.
func pushTrigger(yaml string) string {
	lines := yamlLines(yaml)
	// at is the line's text, "" past the end.
	at := func(i int) string {
		if i < len(lines) {
			return lines[i]
		}
		return ""
	}
	for i := range lines {
		r := strings.TrimRight(lines[i], " \t")
		m := onKey.FindStringIndex(r)
		if m == nil {
			continue
		}
		v := r[m[1]:]
		if v != "" && v[0] != ' ' && v[0] != '\t' {
			continue
		}
		v = bare(v)
		if opens(v) {
			return flow(v, i, lines)
		}
		if v != "" {
			return answerOf(event(v))
		}
		// Under on:, a list or a map in brackets, or, at its first indentation, the items of a list or the keys
		// of a map, as its first line says. In a map, a list written there, at the indentation of its key
		// (schedule: then - cron: ...), belongs to that key: its items are not events.
		indent, events, push, listed := -1, 0, false, false
		for j := i + 1; j < len(lines); j++ {
			child := at(j)
			item := bare(child)
			if item == "" {
				continue
			}
			if child[0] != ' ' && child[0] != '\t' && child[0] != '-' {
				break
			}
			depth := len(child) - len(strings.TrimLeft(child, " \t"))
			if indent < 0 {
				indent = depth
				listed = item[0] == '-'
				if opens(item) {
					return flow(item, j, lines)
				}
			}
			if depth != indent || (item[0] == '-') != listed {
				continue
			}
			var e string
			if listed {
				e = bare(item[1:])
			} else {
				e = bare(afterColon.ReplaceAllString(item, ""))
			}
			events++
			push = push || event(e)
		}
		return answerOf(events == 0 || push)
	}
	return "push"
}

// answerOf is pushTrigger's answer for whether there may be a push trigger.
func answerOf(push bool) string {
	if push {
		return "push"
	}
	return "no"
}

// yamlLines are the lines of the file, as YAML reads them: a CR ends one too, alone or before the LF.
func yamlLines(text string) []string {
	text = strings.TrimSuffix(text, "\n")
	var out []string
	for rec := range strings.SplitSeq(text, "\n") {
		rec = strings.TrimSuffix(rec, "\r")
		out = append(out, strings.Split(rec, "\r")...)
	}
	return out
}

// bare is the text without its comment and its quotes.
func bare(t string) string {
	if strings.HasPrefix(t, "#") {
		t = ""
	} else if m := commentMark.FindStringIndex(t); m != nil {
		t = t[:m[0]]
	}
	t = strings.Trim(t, " \t")
	if len(t) >= 2 && t[0] == t[len(t)-1] && (t[0] == '"' || t[0] == '\'') {
		t = t[1 : len(t)-1]
	}
	return t
}

// opens tells whether t starts a list or a map in brackets.
func opens(t string) bool {
	return strings.HasPrefix(t, "[") || strings.HasPrefix(t, "{")
}

// flow tells whether push is in the list or the map in brackets that starts with t, on line at, read over the
// lines after it up to its closing bracket.
func flow(t string, at int, lines []string) string {
	o := t[:1]
	c := "}"
	if o == "[" {
		c = "]"
	}
	for strings.Count(t, o) > strings.Count(t, c) && at < len(lines)-1 {
		at++
		t += " " + bare(lines[at])
	}
	return answerOf(pushWord.MatchString(" " + t + " "))
}

// event tells whether this event, read as a name, is push or one it cannot tell.
func event(e string) bool {
	return e == "push" || !eventName.MatchString(e)
}
