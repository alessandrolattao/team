package cli

import "testing"

// The workflow files team main-ci reads a push trigger from, as GitHub writes them: none, one on tags alone, or
// any other.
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
		{"a map: push with tags and a branch filter counts", "on:\n  push:\n    tags: [v*]\n    branches-ignore: [main]\njobs:\n  push:\n", "push"},
		{"push with tags and a path filter counts", "on:\n  push:\n    tags: [v*]\n    paths: [cmd/**]\n", "push"},
		{"push with branches alone counts", "on:\n  push:\n    branches: [main]\n", "push"},
		{"push with no filter counts", "on:\n  push:\n  workflow_dispatch:\n", "push"},
		{"push with an empty value counts", "on:\n  push: ~\n", "push"},
		{"push with tags alone runs only on tags", "on:\n  push:\n    tags: [\"v*\"]\n  workflow_dispatch:\n    inputs:\n      dry_run:\n        type: boolean\njobs:\n  release:\n", "tags"},
		{"tags-ignore alone too", "on:\n  push:\n    tags-ignore:\n      - nightly\n", "tags"},
		{"tags with its list at its own indentation, a comment among the filters", "on:\n  push:\n    # branches: [main]\n    tags:\n    - v*\n", "tags"},
		{"push with a list under it is no filter: it counts", "on:\n  push:\n    - tags\n", "push"},
		{"push with its filters in brackets on its line", "on:\n  push: {tags: [v*]}\n  workflow_dispatch:\n", "tags"},
		{"and over several lines, with a branch filter", "on:\n  push: {tags: [v*],\n    branches: [main]}\n", "push"},
		{"a map on on:'s line, push with tags alone", "on: {push: {tags: ['v*', \"x,y\"]}, workflow_dispatch: {}}\n", "tags"},
		{"a map on on:'s line, push with tags and paths", "on: {push: {tags: [v*], paths: [x]}}\n", "push"},
		{"a map on on:'s line, push with no filter", "on: {push, pull_request}\n", "push"},
		{"a map on on:'s line with no push, the word only in a filter", "on: {pull_request: {branches: [push]}}\n", "no"},
		{"a map on on:'s line it cannot read: push when the word is in it", "on: {push: {tags: [v*]}} x\n", "push"},
		{"a map under on:, push with tags alone", "on:\n  {push: {tags: [v*]},\n   workflow_dispatch: {}}\njobs:\n", "tags"},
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
