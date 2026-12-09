package state

import "testing"

// Versions ordered as sort -V orders them: the plugin's update and the dispatcher's hand-over go by it.
func TestVersionOrder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		less bool
	}{
		{"0.9.0", "0.10.0", true},
		{"9.9.9", "9.9.10", true},
		{"9.9.10", "9.9.9", false},
		{"0.0.1", "9.9.9", true},
		{"1.0.0", "1.0.0", false},
		{"", "0.0.1", true},
		{"1.0", "1.0.1", true},
		{"1.0.0~rc1", "1.0.0", true},
		{"01.2", "1.2", true}, // equal as versions: the plain text order
	} {
		if got := VersionLess(c.a, c.b); got != c.less {
			t.Errorf("VersionLess(%q, %q) = %v, want %v", c.a, c.b, got, c.less)
		}
	}
	if !Newer("9.9.10", "9.9.9") || Newer("9.9.9", "9.9.9") || Newer("0.0.1", "9.9.9") || !Newer("0.0.1", "") {
		t.Error("Newer: a newer version only, and any version against none")
	}
	if !Behind("", "9.9.9") || !Behind("9.9.8", "9.9.9") || Behind("9.9.9", "9.9.9") || Behind("9.9.10", "9.9.9") {
		t.Error("Behind: an older version, or none recorded")
	}
}
