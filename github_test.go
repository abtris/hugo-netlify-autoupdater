package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/go-github/v93/github"
	"github.com/hashicorp/go-version"
)

// newTestClient returns a client authenticated with GITHUB_TOKEN when it is
// set, to avoid the 60 requests/hour unauthenticated rate limit. For public
// repos the unauthenticated client works too, just with the lower limit.
func newTestClient(t *testing.T) *github.Client {
	t.Helper()
	var opts []github.ClientOptionsFunc
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		opts = append(opts, github.WithAuthToken(token))
	}
	client, err := github.NewClient(opts...)
	if err != nil {
		t.Fatalf("Get error %v", err)
	}
	return client
}

func TestGetCurrentHugoVersion(t *testing.T) {
	t.Parallel()
	expected := "0.81.0"

	var ctx = context.Background()
	client := newTestClient(t)
	// public repo as source
	sourceOwner := "gohugoio"
	sourceRepo := "hugo"
	real, _, _, err := getCurrentHugoVersion(ctx, client, sourceOwner, sourceRepo)
	if err != nil {
		t.Fatalf("Get error %v", err)
	}
	expectedVersion, _ := version.NewVersion(expected)
	realVersion, _ := version.NewVersion(real)
	if expectedVersion.GreaterThanOrEqual(realVersion) {
		t.Errorf("Real version %v is greater than expected %v)", realVersion, expectedVersion)
	}
}

func TestGetCurrentDeployedVersion(t *testing.T) {
	t.Parallel()
	expected := "0.83.1"

	var ctx = context.Background()
	client := newTestClient(t)

	real, _, err := getCurrentDeployedVersion(ctx, client, "abtris", "12ApiaryTest", "netlify.toml", "master")
	if err != nil {
		t.Fatalf("Get error %v", err)
	}

	if real != expected {
		t.Errorf("Expected %v and real %v)", expected, real)
	}
}

func TestIsNewVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		hugoVersion    string
		netlifyVersion string
		result         bool
	}{
		{name: "Equal", hugoVersion: "0.10.1", netlifyVersion: "0.10.1", result: false},
		{name: "Lower", hugoVersion: "0.10.1", netlifyVersion: "0.10.2", result: false},
		{name: "New", hugoVersion: "0.10.2", netlifyVersion: "0.10.1", result: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := isNewVersion(test.hugoVersion, test.netlifyVersion)
			if result != test.result {
				t.Errorf("Expected %v and real %v)", test.result, result)
			}
		})
	}
}

func TestSanitizeMentions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "Empty", input: "", expected: ""},
		{name: "StartOfText", input: "@bep fixed it", expected: "bep fixed it"},
		{name: "StartOfLine", input: "notes\n@bep fixed it", expected: "notes\nbep fixed it"},
		{name: "InSentence", input: "Thanks to @jmooring for the fix", expected: "Thanks to jmooring for the fix"},
		{name: "MultipleMentions", input: "@bep @jmooring", expected: "bep jmooring"},
		{name: "MarkdownLink", input: "[@bep](https://github.com/bep)", expected: "[bep](https://github.com/bep)"},
		{name: "InParens", input: "(@bep)", expected: "(bep)"},
		{name: "Emphasized", input: "*@bep*", expected: "*bep*"},
		{name: "Team", input: "cc @gohugoio/maintainers here", expected: "cc gohugoio/maintainers here"},
		{name: "DashedHandle", input: "by @some-user today", expected: "by some-user today"},
		{name: "Email", input: "updater-bot@github.com", expected: "updater-bot@github.com"},
		{name: "URLPath", input: "https://example.com/@bep", expected: "https://example.com/@bep"},
		{name: "NoMention", input: "Update Hugo to version 0.150.0", expected: "Update Hugo to version 0.150.0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := sanitizeMentions(test.input)
			if result != test.expected {
				t.Errorf("Expected %q and real %q)", test.expected, result)
			}
		})
	}
}

func TestGetPullRequestBody(t *testing.T) {
	t.Parallel()
	expected := "[hugo-updater] Update Hugo to version 0.150.0\nMore details in https://github.com/gohugoio/hugo/releases/tag/v0.150.0\n\nThanks to bep for the fix"
	body := getPullRequestBody(
		"[hugo-updater] Update Hugo to version 0.150.0",
		"https://github.com/gohugoio/hugo/releases/tag/v0.150.0",
		"Thanks to @bep for the fix",
	)
	if body != expected {
		t.Errorf("Expected %q and real %q)", expected, body)
	}
}

func TestCreatePullRequestReplacesOldUpdates(t *testing.T) {
	t.Parallel()
	const pulls = "/repos/owner/repo/pulls"
	const comments = "/repos/owner/repo/issues/12/comments"
	const firstPage = `[
		{"number":15,"title":"[hugo-updater] Update Hugo to version 0.100.0","head":{"ref":"updater/version-0.100.0","repo":{"full_name":"owner/repo"}}},
		{"number":14,"title":"[hugo-updater] Update Hugo to version 0.99.0","head":{"ref":"manual","repo":{"full_name":"owner/repo"}}},
		{"number":13,"title":"[hugo-updater] Update Hugo to version 0.99.0","head":{"ref":"updater/version-0.99.0","repo":{"full_name":"fork/repo"}}},
		{"number":12,"title":"[hugo-updater] Update Hugo to version 0.99.0","head":{"ref":"updater/version-0.99.0","repo":{"full_name":"owner/repo"}}}
	]`
	const secondPage = `[
		{"number":11,"title":"[hugo-updater] Update Hugo to version 0.101.0","head":{"ref":"updater/version-0.101.0","repo":{"full_name":"owner/repo"}}},
		{"number":10,"title":"Manual update","head":{"ref":"updater/version-0.98.0","repo":{"full_name":"owner/repo"}}},
		{"number":9,"title":"[hugo-updater] Update Hugo to version 0.98.0","head":{"ref":"updater/version-0.98.0","repo":{"full_name":"owner/repo"}}}
	]`
	for _, test := range []struct {
		name   string
		failAt string
	}{
		{name: "Success"},
		{name: "CreateFailed", failAt: "POST " + pulls},
		{name: "ListFailed", failAt: "GET " + pulls},
		{name: "CommentFailed", failAt: "POST " + comments},
		{name: "CloseFailed", failAt: "PATCH " + pulls + "/12"},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := []string{
				"POST " + pulls, "GET " + pulls, "GET " + pulls,
				"POST " + comments, "PATCH " + pulls + "/12",
				"POST /repos/owner/repo/issues/9/comments", "PATCH " + pulls + "/9",
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := r.Method + " " + r.URL.Path
				if len(want) == 0 || call != want[0] {
					t.Errorf("Unexpected request %s", call)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				want = want[1:]
				if call == test.failAt {
					want = nil
					http.Error(w, "failed", http.StatusInternalServerError)
					return
				}
				switch call {
				case "POST " + pulls:
					fmt.Fprint(w, `{"number":15,"html_url":"https://github.com/owner/repo/pull/15"}`)
				case "GET " + pulls:
					query := r.URL.Query()
					if query.Get("base") != "main" || query.Get("state") != "open" {
						t.Errorf("Unexpected list query %s", r.URL.RawQuery)
					}
					if query.Get("page") == "2" {
						fmt.Fprint(w, secondPage)
					} else {
						w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=2>; rel="next"`, r.Host, pulls))
						fmt.Fprint(w, firstPage)
					}
				default:
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if r.Method == "POST" && !strings.Contains(body["body"], "#15") {
						t.Errorf("Missing replacement reference in %v", body)
					}
					if r.Method == "PATCH" && body["state"] != "closed" {
						t.Errorf("Expected close, got %v", body)
					}
					fmt.Fprint(w, "{}")
				}
			}))
			defer server.Close()
			client, err := github.NewClient(github.WithURLs(github.Ptr(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}
			err = createPullRequest(context.Background(), client, "owner", "repo", "main", "0.100.0", "", "", getCommitBranch("0.100.0"))
			if (err != nil) != (test.failAt != "") {
				t.Errorf("Unexpected result %v", err)
			}
			if len(want) > 0 {
				t.Errorf("Missing requests %v", want)
			}
		})
	}
}

func TestGetRepoPath(t *testing.T) {
	t.Parallel()
	input := "owner/repo"
	expectedOwner := "owner"
	expectedRepo := "repo"
	owner, repo := getRepoPath(input)

	if owner != expectedOwner {
		t.Errorf("Expected %v and real %v)", expectedOwner, owner)
	}
	if repo != expectedRepo {
		t.Errorf("Expected %v and real %v)", expectedRepo, repo)
	}
}
