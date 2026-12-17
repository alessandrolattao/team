// Package team holds the plugin's own files the CLI needs, embedded when it is built, so they are always the
// binary's version: the briefs the agents start with and the plugin's manifest.
package team

import (
	"embed"
	"encoding/json"
)

// Briefs are briefs/<role>.md, read as briefs/dev.md, briefs/qa.md, briefs/reviewer.md and briefs/spike.md, and
// briefs/common.md, the rules every brief shares.
//
//go:embed briefs/*.md
var Briefs embed.FS

//go:embed .claude-plugin/plugin.json
var manifest []byte

// Brief returns the brief of that file name (dev.md, qa.md, reviewer.md, spike.md, common.md).
func Brief(name string) (string, error) {
	b, err := Briefs.ReadFile("briefs/" + name)
	return string(b), err
}

// Repository is the plugin's repository as its manifest names it (its "repository"), "" when it names none.
func Repository() string {
	var m struct {
		Repository string `json:"repository"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return ""
	}
	return m.Repository
}
