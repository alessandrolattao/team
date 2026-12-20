package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/alessandrolattao/team/internal/ojson"
)

// The order of the queue for the main checkout: the one it is kept for, then the ones that waited forever, then
// the highest response ratio (minutes waited / its minutes), the first to join on a tie.
func TestOrderQueue(t *testing.T) {
	const now = 10_000
	cases := []struct {
		name  string
		queue []string
		times []string
		kept  string
		want  []string
	}{
		{
			name:  "kept first, then the old ones in their order, then by minutes waited over its minutes",
			queue: []string{"a", "b", "c", "d", "e", "old2"},
			times: []string{
				"a\t9400\t5",  // 10 minutes waited, 5 asked: 2
				"b\t9700\t1",  // 5 waited, 1 asked: 5
				"c\t9000\t30", // 16.7 waited, 30 asked: 0.56
				"e\t9900\t10", // kept for it
			},
			kept: "e",
			want: []string{"e", "d", "old2", "b", "a", "c"},
		},
		{
			name:  "a tie: the one that joined first",
			queue: []string{"g", "f"},
			times: []string{"f\t9000\t10", "g\t9400\t6"}, // 1000/600 and 600/360: both 5/3
			want:  []string{"f", "g"},
		},
		{
			name:  "a slow one is not left waiting forever: its ratio grows with its wait",
			queue: []string{"quick", "slow"},
			times: []string{"quick\t9900\t1", "slow\t1000\t60"}, // 1.7 against 2.5
			want:  []string{"slow", "quick"},
		},
		{
			name:  "joined at 0, after a request again by an older version: it waited forever",
			queue: []string{"quick", "zero"},
			times: []string{"quick\t9000\t1", "zero\t0\t5"},
			want:  []string{"zero", "quick"},
		},
		{
			name:  "a line whose time or minutes are not whole numbers, minutes 0 too, does not count",
			queue: []string{"ok", "nan", "none", "short"},
			times: []string{"ok\t9000\t1", "nan\tx\t5", "none\t9000\t0", "short\t9000"},
			want:  []string{"nan", "none", "short", "ok"},
		},
		{
			name:  "of two lines of one id the last counts",
			queue: []string{"a", "b"},
			times: []string{"a\t9900\t1", "b\t9000\t1", "a\t1000\t1"},
			want:  []string{"a", "b"},
		},
		{
			name:  "an id twice in the queue, or with more on its line, counts once",
			queue: []string{"a\tmore", "b", "a", ""},
			want:  []string{"a", "b"},
		},
		{
			name:  "a time in the future counts as no wait",
			queue: []string{"future", "now"},
			times: []string{"future\t20000\t1", "now\t9940\t1"},
			want:  []string{"now", "future"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := orderQueue(c.queue, c.times, c.kept, now); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// row is a queue row from its JSON.
func row(t *testing.T, text string) queueRow {
	t.Helper()
	o, err := ojson.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// The order of team queue: Priority Urgent, High, Medium, Low, then none, the oldest first in each.
func TestSortQueue(t *testing.T) {
	rows := []queueRow{
		row(t, `{"number":9,"priority":null}`),
		row(t, `{"number":7,"priority":"Low"}`),
		row(t, `{"number":3,"priority":"Urgent"}`),
		row(t, `{"number":5,"priority":"High"}`),
		row(t, `{"number":2,"priority":"Low"}`),
		row(t, `{"number":4,"priority":"Medium"}`),
		row(t, `{"number":1,"priority":"Other"}`),
		row(t, `{"number":8,"priority":"Urgent"}`),
	}
	sortQueue(rows)
	var got []string
	for _, r := range rows {
		got = append(got, r.String("number"))
	}
	if want := "3 8 5 4 2 7 1 9"; strings.Join(got, " ") != want {
		t.Errorf("got %v, want %s", got, want)
	}
}

// What a queue row says of an issue: its fields, what blocks it, whether it has technical decisions written by
// the team's account, and whether a machine may take it. Its comments are read only for an issue the rest makes
// workable: decisions is null for any other, never false.
func TestRowOf(t *testing.T) {
	node := func(assignees, labels, status, blocked string) *ojson.Object {
		return row(t, `{"number":12,"title":"T","assignees":{"nodes":[`+assignees+`]},"labels":{"nodes":[`+labels+`]},"status":`+status+`,
			"blockedBy":{"nodes":[`+blocked+`]},
			"issueFieldValues":{"nodes":[{"name":"High","field":{"name":"Priority"}},{"name":"S","field":{"name":"Effort"}},{}]}}`)
	}
	const ready = `{"name":"ready for development"}`
	const team = `{"login":"tester"}`
	cases := []struct {
		name, assignees, labels, status, blocked string
		decided                                  bool
		read                                     string
		want                                     string
	}{
		{"ready, not started, unblocked, with decisions: workable", team, ready, `{"name":"Todo","category":{"key":"planned"}}`, ``, true, "12",
			`{"number":12,"title":"T","assignees":["tester"],"priority":"High","effort":"S","blockedBy":[],"question":false,"ready":true,"status":"planned","statusName":"Todo","backlog":false,"decisions":true,"workable":true}`},
		{"ready, not started, unblocked, with no decisions from the team's account: not workable", team, ready, `{"name":"Todo","category":{"key":"planned"}}`, ``, false, "12",
			`{"number":12,"title":"T","assignees":["tester"],"priority":"High","effort":"S","blockedBy":[],"question":false,"ready":true,"status":"planned","statusName":"Todo","backlog":false,"decisions":false,"workable":false}`},
		{"not ready: backlog, its comments not read", team, ``, `null`, ``, true, "",
			`{"number":12,"title":"T","assignees":["tester"],"priority":"High","effort":"S","blockedBy":[],"question":false,"ready":false,"status":null,"statusName":null,"backlog":true,"decisions":null,"workable":false}`},
		{"started: not workable, its comments not read", team, ready, `{"name":"In progress","category":{"key":"started"}}`, ``, true, "",
			`{"number":12,"title":"T","assignees":["tester"],"priority":"High","effort":"S","blockedBy":[],"question":false,"ready":true,"status":"started","statusName":"In progress","backlog":false,"decisions":null,"workable":false}`},
		{"a question: not workable, its comments not read", team, ready + `,{"name":"question"}`, `null`, ``, true, "",
			`{"number":12,"title":"T","assignees":["tester"],"priority":"High","effort":"S","blockedBy":[],"question":true,"ready":true,"status":null,"statusName":null,"backlog":false,"decisions":null,"workable":false}`},
		{"blocked by open issues, here by number, elsewhere by owner/name#n; closed ones do not count", team, ready, `null`,
			`{"number":3,"state":"OPEN","repository":{"nameWithOwner":"test/repo"}},{"number":4,"state":"CLOSED","repository":{"nameWithOwner":"test/repo"}},{"number":5,"state":"OPEN","repository":{"nameWithOwner":"other/lib"}}`, true, "",
			`{"number":12,"title":"T","assignees":["tester"],"priority":"High","effort":"S","blockedBy":[3,"other/lib#5"],"question":false,"ready":true,"status":null,"statusName":null,"backlog":false,"decisions":null,"workable":false}`},
		{"ready but assigned to nobody: not workable, its comments not read", ``, ready, `{"name":"Todo","category":{"key":"planned"}}`, ``, true, "",
			`{"number":12,"title":"T","assignees":[],"priority":"High","effort":"S","blockedBy":[],"question":false,"ready":true,"status":"planned","statusName":"Todo","backlog":false,"decisions":null,"workable":false}`},
		{"ready but assigned to another account only: not workable, its comments not read", `{"login":"octocat"}`, ready, `{"name":"Todo","category":{"key":"planned"}}`, ``, true, "",
			`{"number":12,"title":"T","assignees":["octocat"],"priority":"High","effort":"S","blockedBy":[],"question":false,"ready":true,"status":"planned","statusName":"Todo","backlog":false,"decisions":null,"workable":false}`},
		{"assigned to the team's account among others: workable", `{"login":"octocat"},` + team, ready, `{"name":"Todo","category":{"key":"planned"}}`, ``, true, "12",
			`{"number":12,"title":"T","assignees":["octocat","tester"],"priority":"High","effort":"S","blockedBy":[],"question":false,"ready":true,"status":"planned","statusName":"Todo","backlog":false,"decisions":true,"workable":true}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var read []string
			decided := func(issue string) bool {
				read = append(read, issue)
				return c.decided
			}
			if got := string(ojson.Marshal(rowOf(node(c.assignees, c.labels, c.status, c.blocked), "test/repo", "tester", decided))); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
			if got := strings.Join(read, " "); got != c.read {
				t.Errorf("comments read of [%s], want [%s]", got, c.read)
			}
		})
	}
}
