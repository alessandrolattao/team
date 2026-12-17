package team

import (
	"bytes"
	"os"
	"testing"
)

// The tech lead's skill and the developer's brief keep to their budgets: after a compaction Claude Code keeps only
// the first 5,000 tokens of a skill, about 20,000 bytes, and the developer's brief is standing rules and short steps.
func TestBudgets(t *testing.T) {
	for _, c := range []struct {
		file   string
		body   func([]byte) []byte
		budget int
	}{
		{"skills/tech-lead/SKILL.md", skillBody, 20000},
		{"briefs/dev.md", func(b []byte) []byte { return b }, 12000},
	} {
		b, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		if size := len(c.body(b)); size > c.budget {
			t.Errorf("%s: %d bytes, over its budget of %d", c.file, size, c.budget)
		}
	}
}

// skillBody is a skill without its frontmatter: what follows the line that closes it.
func skillBody(b []byte) []byte {
	const fence = "---\n"
	if !bytes.HasPrefix(b, []byte(fence)) {
		return b
	}
	if _, body, ok := bytes.Cut(b[len(fence):], []byte("\n"+fence)); ok {
		return body
	}
	return b
}
