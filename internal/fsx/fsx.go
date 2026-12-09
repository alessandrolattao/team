// Package fsx reads and writes the team's small state files the way the scripts did: a file read as $(cat ...)
// or sed -n <n>p gives it, a file written in one step through a temporary file beside it and a rename.
package fsx

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
)

// Read is the file's text with its trailing newlines removed, "" when it cannot be read.
func Read(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b), "\n")
}

// Line is the file's line n (from 1), without its newline, "" when it has none or cannot be read.
func Line(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	if n < 1 || n > len(lines) {
		return ""
	}
	return lines[n-1]
}

// Lines are the file's lines, without the empty one after its last newline.
func Lines(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Number is the file's text as a whole number of digits only, and whether it is one.
func Number(path string) (int64, bool) {
	return Digits(Read(path))
}

// Digits is the text as a whole number when it is digits only (as `case $t in "" | *[!0-9]*)` refuses
// anything else), and whether it is.
func Digits(t string) (int64, bool) {
	if t == "" {
		return 0, false
	}
	for _, c := range t {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	return n, err == nil
}

// Exists tells whether the path exists, whatever it is.
func Exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// IsFile tells whether the path is a regular file (or a link to one), as `[ -f ]`.
func IsFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// IsDir tells whether the path is a folder (or a link to one), as `[ -d ]`.
func IsDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// NonEmpty tells whether the path is a file with something in it, as `[ -s ]`.
func NonEmpty(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

// Age is how long ago the path was last modified, and whether it exists.
func Age(path string) (time.Duration, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	return clock.Now().Sub(st.ModTime()), true
}

// OlderThan tells whether the path exists and was last modified more than the minutes ago, as find -mmin +<n>.
func OlderThan(path string, minutes int) bool {
	age, ok := Age(path)
	return ok && age > time.Duration(minutes)*time.Minute
}

// NewerThan tells whether the path exists and was last modified less than the minutes ago, as find -mmin -<n>.
func NewerThan(path string, minutes int) bool {
	age, ok := Age(path)
	return ok && age < time.Duration(minutes)*time.Minute
}

// WriteAtomic writes the text to the file in one step: to tmp, a file beside it, then moved onto it, so a
// reader never finds it half written. The folder must exist.
func WriteAtomic(path, tmp, text string) error {
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		_ = os.Remove(tmp) // nothing to keep of a write that failed
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp) // nothing to keep of a move that failed
		return err
	}
	return nil
}

// Write writes the text to the file, making its folder first.
func Write(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

// Append adds the text at the end of the file, making it when it is not there.
func Append(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		_ = f.Close() // the write's error is the one to tell
		return err
	}
	return f.Close()
}

// Touch makes the file when it is not there, leaving one that is as it is, as `touch` would but without moving
// its time: the scripts touch only files they then read.
func Touch(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// TouchNow makes the file when it is not there and sets its time to now, as `touch`.
func TouchNow(path string) error {
	if err := Touch(path); err != nil {
		return err
	}
	now := clock.Now()
	return os.Chtimes(path, now, now)
}

// Glob is filepath.Glob in the shell's order (sorted), nothing on a bad pattern.
func Glob(pattern string) []string {
	m, err := filepath.Glob(pattern)
	if err != nil {
		return nil
	}
	return m
}

// WithNewline is the text with one newline at its end, as printf '%s\n' writes it.
func WithNewline(text string) string { return text + "\n" }
