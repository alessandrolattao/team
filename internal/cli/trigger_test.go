package cli

import "testing"

// The workflow files team main-ci reads a push trigger from, as GitHub writes them.
func TestPushTrigger(t *testing.T) {
	cases := []struct{ name, yaml, want string }{
		{"a name", "on: push\n", "push"},
		{"another name", "on: workflow_dispatch # push by hand\n", "no"},
		{"a list on one line", "name: x\n\"on\": [pull_request, push]\n", "push"},
		{"a list over several lines", "on: [pull_request,\n  push]\njobs:\n", "push"},
		{"a list with no push", "'on': [pull_request, schedule]\n", "no"},
		{"one item per line", "on:\n- workflow_dispatch\n- push\njobs:\n", "push"},
		{"a list on the line under on:", "on:\n  [pull_request, push]\njobs:\n", "push"},
		{"a map on the line under on:", "on:\n  {push: {branches: [main]}}\njobs:\n", "push"},
		{"a list with no push on the line under on:", "on:\n  [pull_request]\njobs:\n", "no"},
		{"a map whose key's list sits at the key's indentation is no list of events", "name: stale\non:\n  schedule:\n  - cron: '0 0 * * *'\n  workflow_dispatch:\njobs:\n", "no"},
		{"and with push among its keys", "on:\n  schedule:\n  - cron: '0 0 * * *'\n  push:\n    branches:\n    - main\n", "push"},
		{"an item it cannot read as a name: it cannot tell, so push", "on:\n  - [pull_request]\njobs:\n", "push"},
		{"a map: push with filters counts, they are not interpreted", "on:\n  push:\n    tags: [v*]\n    branches-ignore: [main]\njobs:\n  push:\n", "push"},
		{"a map with no push: neither a deeper key nor a later block counts", "on:\n  # push: off\n  pull_request:\n    branches: [push]\n  schedule:\n    - cron: x\njobs:\n  push:\n", "no"},
		{"no on: it cannot tell, so push", "name: x\njobs:\n", "push"},
		{"an alias: it cannot tell, so push", "on: *triggers\n", "push"},
		{"lines that end in \\r\\n", "on: [pull_request]\r\njobs:\r\n", "no"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := pushTrigger(c.yaml); got != c.want {
				t.Errorf("pushTrigger(%q) = %q, want %q", c.yaml, got, c.want)
			}
		})
	}
}
