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
)

// pushTrigger tells whether a workflow file runs on a push, and which. It answers "no" when its top-level on:
// surely has no push trigger, "tags" when its push trigger runs only on the push of a tag (onlyTags), "push"
// otherwise: a push trigger with any other filters (they are not interpreted further), or a file it cannot read,
// so that NO CI comes only from knowing there is none. It reads on: in its three forms, on its own line or under
// it: a name (on: push), a list (on: [push, pull_request], or one item per line) and a map (on: with a push: key
// under it), comments and quotes left out; a push trigger's filters, in a map, as keys under push: or as a map
// in brackets after it. An event it cannot read as a name (an alias, a tag, a nested list) it cannot tell, so
// push.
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
			return answerOf(event(v), false)
		}
		// Under on:, a list or a map in brackets, or, at its first indentation, the items of a list or the keys
		// of a map, as its first line says. In a map, a list written there, at the indentation of its key
		// (schedule: then - cron: ...), belongs to that key: its items are not events.
		indent, events, push, tags, listed := -1, 0, false, false, false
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
			events++
			if listed {
				push = push || event(bare(item[1:]))
				continue
			}
			k, v, _ := strings.Cut(item, ":")
			if k = bare(k); k == "push" && onlyTags(filterKeys(bare(v), j, depth, lines)) {
				tags = true
				continue
			}
			push = push || event(k)
		}
		return answerOf(events == 0 || push, tags)
	}
	return "push"
}

// answerOf is pushTrigger's answer: push when there may be a push trigger that runs on a push to a branch, tags
// when the push trigger runs only on the push of a tag, no when there is none.
func answerOf(push, tags bool) string {
	switch {
	case push:
		return "push"
	case tags:
		return "tags"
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

// flow is pushTrigger's answer for the list or the map in brackets that starts with t, on line at, read over the
// lines after it up to its closing bracket. In a map it reads its keys, and a push's filters (onlyTags); a map it
// cannot read, as a list, counts as push when the word is anywhere in it.
func flow(t string, at int, lines []string) string {
	t = bracketed(t, at, lines)
	if entries, ok := flowMap(t); ok {
		push, tags := false, false
		for _, e := range entries {
			if e.key == "push" && onlyTags(flowKeys(e.value)) {
				tags = true
				continue
			}
			push = push || event(e.key)
		}
		return answerOf(push, tags)
	}
	return answerOf(pushWord.MatchString(" "+t+" "), false)
}

// bracketed is the list or the map in brackets that starts with t, on line at, read over the lines after it up
// to its closing bracket, each without its comment.
func bracketed(t string, at int, lines []string) string {
	o := t[:1]
	c := "}"
	if o == "[" {
		c = "]"
	}
	for strings.Count(t, o) > strings.Count(t, c) && at < len(lines)-1 {
		at++
		t += " " + bare(lines[at])
	}
	return t
}

// onlyTags tells whether a push trigger with these filters, its keys, runs only on the push of a tag: tags or
// tags-ignore and no other, as GitHub's documentation says ("If you define only tags/tags-ignore or only
// branches/branches-ignore, the workflow won't run for events affecting the undefined Git ref"). No filter, or
// any other (branches, branches-ignore, paths, paths-ignore), and it may run on a push to a branch.
func onlyTags(keys []string) bool {
	for _, k := range keys {
		if k != "tags" && k != "tags-ignore" {
			return false
		}
	}
	return len(keys) > 0
}

// filterKeys are the keys of the push trigger whose key push: is on line at, at indentation depth, v what
// follows its colon: the keys under it, at the first indentation deeper than its own, or those of the map in
// brackets after it. None when it has none, or they are written another way. As under on:, a list written at
// the indentation of a key (tags: then - v*) belongs to that key: its items are not keys.
func filterKeys(v string, at, depth int, lines []string) []string {
	if v != "" {
		if !strings.HasPrefix(v, "{") {
			return nil
		}
		return flowKeys(bracketed(v, at, lines))
	}
	var keys []string
	indent := -1
	for j := at + 1; j < len(lines); j++ {
		item := bare(lines[j])
		if item == "" {
			continue
		}
		d := len(lines[j]) - len(strings.TrimLeft(lines[j], " \t"))
		if d <= depth {
			break
		}
		if indent < 0 {
			indent = d
			if item[0] == '-' || opens(item) {
				return nil
			}
		}
		if d != indent || item[0] == '-' {
			continue
		}
		k, _, _ := strings.Cut(item, ":")
		keys = append(keys, bare(k))
	}
	return keys
}

// flowKeys are the keys of the map in brackets t; none when t is no such map.
func flowKeys(t string) []string {
	entries, ok := flowMap(t)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		keys = append(keys, e.key)
	}
	return keys
}

// flowEntry is a key of a map in brackets, and its value as written.
type flowEntry struct{ key, value string }

// flowMap reads the map in brackets t, {a: x, b: {c: y}}, at its first level: its keys, without their quotes,
// and their values as written. It reads one only when t is that map whole, its brackets and quotes closed and
// nothing after it.
func flowMap(t string) ([]flowEntry, bool) {
	if !strings.HasPrefix(t, "{") {
		return nil, false
	}
	var entries []flowEntry
	// add takes the entry written in t[from:to], unless it is empty, as after the last comma.
	add := func(from, to int) {
		e := strings.TrimSpace(t[from:to])
		if e == "" {
			return
		}
		k, v, _ := strings.Cut(e, ":")
		entries = append(entries, flowEntry{bare(k), strings.TrimSpace(v)})
	}
	depth, start := 0, 1
	var quote byte
	for i := 1; i < len(t); i++ {
		c := t[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '[' || c == '{':
			depth++
		case c == ']' || (c == '}' && depth > 0):
			depth--
		case c == '}':
			add(start, i)
			return entries, strings.TrimSpace(t[i+1:]) == ""
		case c == ',' && depth == 0:
			add(start, i)
			start = i + 1
		}
	}
	return nil, false
}

// event tells whether this event, read as a name, is push or one it cannot tell.
func event(e string) bool {
	return e == "push" || !eventName.MatchString(e)
}
