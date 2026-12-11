package cli

import "testing"

// activeGitHubToken reads, in gh auth status --json hosts, the login and token source of github.com's active
// account, whichever hosts and accounts are beside it, and is false when github.com has no active account or the
// output is not that JSON.
func TestActiveGitHubToken(t *testing.T) {
	for _, tc := range []struct {
		name, out     string
		login, source string
		ok            bool
	}{
		{"one account, its token in the keyring",
			`{"hosts":{"github.com":[{"state":"success","active":true,"host":"github.com","login":"octo","tokenSource":"keyring","scopes":"gist, read:org, repo","gitProtocol":"ssh"}]}}`,
			"octo", "keyring", true},
		{"its token in gh's config file: the file's path",
			`{"hosts":{"github.com":[{"state":"success","active":true,"host":"github.com","login":"octo","tokenSource":"/home/u/.config/gh/hosts.yml","gitProtocol":"https"}]}}`,
			"octo", "/home/u/.config/gh/hosts.yml", true},
		{"from an environment variable",
			`{"hosts":{"github.com":[{"state":"success","active":true,"host":"github.com","login":"octo","tokenSource":"GH_TOKEN","gitProtocol":""}]}}`,
			"octo", "GH_TOKEN", true},
		{"the active one of two accounts, another host beside it",
			`{"hosts":{"ghe.example.com":[{"active":true,"host":"ghe.example.com","login":"work","tokenSource":"/x/hosts.yml"}],"github.com":[{"active":false,"host":"github.com","login":"old","tokenSource":"/x/hosts.yml"},{"active":true,"host":"github.com","login":"octo","tokenSource":"keyring"}]}}`,
			"octo", "keyring", true},
		{"an account that failed its check keeps its source",
			`{"hosts":{"github.com":[{"state":"error","error":"HTTP 401: Bad credentials","active":true,"host":"github.com","login":"octo","tokenSource":"keyring"}]}}`,
			"octo", "keyring", true},
		{"no active account on github.com", `{"hosts":{"github.com":[{"active":false,"host":"github.com","login":"old","tokenSource":"keyring"}]}}`, "", "", false},
		{"only another host", `{"hosts":{"ghe.example.com":[{"active":true,"host":"ghe.example.com","login":"work","tokenSource":"keyring"}]}}`, "", "", false},
		{"logged in nowhere", `{"hosts":{}}`, "", "", false},
		{"no output (gh missing)", ``, "", "", false},
		{"not JSON", `You are not logged into any GitHub hosts. To log in, run: gh auth login`, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			login, source, ok := activeGitHubToken(tc.out)
			if login != tc.login || source != tc.source || ok != tc.ok {
				t.Errorf("activeGitHubToken = %q, %q, %v; want %q, %q, %v", login, source, ok, tc.login, tc.source, tc.ok)
			}
		})
	}
}
