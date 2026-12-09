package state

// VersionLess orders two texts as GNU sort -V orders version numbers (gnulib's verrevcmp): runs of digits
// compare as numbers, everything else character by character, letters before other characters, `~` before the
// end of the text. Equal versions fall back to the plain text order, as sort does.
func VersionLess(a, b string) bool {
	if c := verrevcmp(a, b); c != 0 {
		return c < 0
	}
	return a < b
}

// Newer tells whether version is newer than than; any version is newer than none (sort -V puts "" first).
func Newer(version, than string) bool {
	return version != than && !VersionLess(version, than)
}

// Behind tells whether version is older than newest; an empty version (none recorded) is.
func Behind(version, newest string) bool {
	return version == "" || (version != newest && VersionLess(version, newest))
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func order(s string, pos int) int {
	if pos >= len(s) {
		return -1
	}
	c := s[pos]
	switch {
	case isDigit(c):
		return 0
	case isAlpha(c):
		return int(c)
	case c == '~':
		return -2
	default:
		return int(c) + 256
	}
}

func verrevcmp(s1, s2 string) int {
	i, j := 0, 0
	for i < len(s1) || j < len(s2) {
		firstDiff := 0
		for (i < len(s1) && !isDigit(s1[i])) || (j < len(s2) && !isDigit(s2[j])) {
			c1, c2 := order(s1, i), order(s2, j)
			if c1 != c2 {
				return c1 - c2
			}
			i++
			j++
		}
		for i < len(s1) && s1[i] == '0' {
			i++
		}
		for j < len(s2) && s2[j] == '0' {
			j++
		}
		for i < len(s1) && j < len(s2) && isDigit(s1[i]) && isDigit(s2[j]) {
			if firstDiff == 0 {
				firstDiff = int(s1[i]) - int(s2[j])
			}
			i++
			j++
		}
		if i < len(s1) && isDigit(s1[i]) {
			return 1
		}
		if j < len(s2) && isDigit(s2[j]) {
			return -1
		}
		if firstDiff != 0 {
			return firstDiff
		}
	}
	return 0
}
