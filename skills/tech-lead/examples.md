# Examples

## A `## Technical decisions` comment

<example>
## Technical decisions

1. **The export writes CSV only**, UTF-8, with a header row. (tech lead, decided with the user, 2026-03-02)
2. **`internal/export/csv.go` builds the file**; the HTTP handler only streams it. (tech lead, decided with the user, 2026-03-02)
3. **Checks**: the unit tests of `csv.go` and the end-to-end export test.

### Decided autonomously
- The file is named `<report>-<YYYY-MM-DD>.csv`. Why: decision 1 and the repository's other downloads. (tech lead, decided autonomously, 2026-03-02)
</example>
