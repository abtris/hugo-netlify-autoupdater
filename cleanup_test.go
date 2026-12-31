package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-github/v93/github"
)

func TestCleanupSupersededPRs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"success", "no replacement", "replacement closed", "wrong account", "page error", "retry", "comment failure", "retargeted"} {
		t.Run(name, func(t *testing.T) {
			const repo = "owner/repo"
			const base = "main"
			const marker = "Superseded by #20."
			const path = "/repos/owner/repo"

			makePR := func(n int, v string) map[string]any {
				return map[string]any{
					"number": n, "title": updateTitlePrefix + v, "state": "open",
					"user": map[string]any{"id": 42},
					"head": map[string]any{"ref": getCommitBranch(v), "repo": map[string]any{"full_name": repo}},
					"base": map[string]any{"ref": base, "repo": map[string]any{"full_name": repo}},
				}
			}
			latest := makePR(20, "0.100.0")
			old1, old2 := makePR(11, "0.99.0"), makePR(12, "0.98.0")
			manual := makePR(13, "0.97.0")
			manual["title"] = "Manual upgrade"
			foreign := makePR(14, "0.97.0")
			foreign["user"] = map[string]any{"id": 99}
			fork := makePR(15, "0.97.0")
			fork["head"].(map[string]any)["repo"] = map[string]any{"full_name": "fork/repo"}
			otherBase := makePR(16, "0.97.0")
			otherBase["base"].(map[string]any)["ref"] = "develop"
			draft := makePR(17, "0.97.0")
			draft["draft"] = true
			manualBranch := makePR(18, "0.97.0")
			manualBranch["head"].(map[string]any)["ref"] = "manual"
			first := []any{old1, old2, manual, foreign, fork, otherBase, draft, manualBranch, makePR(19, "not-a-version"), makePR(21, "0.101.0")}
			second := []any{latest}
			if name == "no replacement" {
				second = nil
			}
			commented := map[int]bool{}
			closed := map[int]bool{}
			var writes []string
			denyFirstClose := name == "retry"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
				switch {
				case r.URL.Path == "/user" && r.Method == "GET":
					id := 42
					if name == "wrong account" {
						id = 99
					}
					send(map[string]any{"id": id})
				case r.URL.Path == path+"/pulls" && r.Method == "GET":
					if r.URL.Query().Get("base") != base || r.URL.Query().Get("state") != "open" {
						t.Errorf("unexpected list query: %v", r.URL.Query())
					}
					if r.URL.Query().Get("page") == "2" {
						if name == "page error" {
							http.Error(w, "unavailable", 500)
							return
						}
						send(second)
					} else {
						w.Header().Set("Link", fmt.Sprintf("<http://%s%s/pulls?state=open&base=main&page=2>; rel=\"next\"", r.Host, path))
						open := []any{}
						for _, p := range first {
							if !closed[p.(map[string]any)["number"].(int)] {
								open = append(open, p)
							}
						}
						send(open)
					}
				case strings.HasPrefix(r.URL.Path, path+"/pulls/"):
					n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, path+"/pulls/"))
					if r.Method == "GET" {
						switch n {
						case 20:
							if name == "replacement closed" {
								latest["state"] = "closed"
							}
							send(latest)
						case 11:
							if name == "retargeted" {
								old1["base"].(map[string]any)["ref"] = "develop"
							}
							send(old1)
						case 12:
							send(old2)
						default:
							t.Errorf("unexpected PR read: %d", n)
							http.NotFound(w, r)
						}
						return
					}
					if r.Method != "PATCH" || (n != 11 && n != 12) {
						t.Errorf("unexpected mutation: %s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					if body["state"] != "closed" || !commented[n] {
						t.Errorf("close before comment, or unexpected body: %v", body)
					}
					writes = append(writes, fmt.Sprintf("close:%d", n))
					if n == 11 && denyFirstClose {
						denyFirstClose = false
						http.Error(w, "unavailable", 500)
						return
					}
					closed[n] = true
					send(map[string]any{})
				case strings.HasPrefix(r.URL.Path, path+"/issues/") && strings.HasSuffix(r.URL.Path, "/comments"):
					n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, path+"/issues/"), "/comments"))
					if n != 11 && n != 12 {
						t.Errorf("unexpected comment target: %d", n)
						http.NotFound(w, r)
						return
					}
					if r.Method == "GET" {
						if commented[n] {
							send([]any{map[string]any{"user": map[string]any{"id": 42}, "body": marker}})
						} else {
							// Same text by someone else is not our comment.
							send([]any{map[string]any{"user": map[string]any{"id": 99}, "body": marker}})
						}
						return
					}
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					if r.Method != "POST" || body["body"] != marker || commented[n] {
						t.Errorf("unexpected or duplicate comment: %v", body)
					}
					writes = append(writes, fmt.Sprintf("comment:%d", n))
					if name == "comment failure" && n == 11 {
						http.Error(w, "unavailable", 500)
						return
					}
					commented[n] = true
					send(map[string]any{})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client, err := github.NewClient(github.WithURLs(github.Ptr(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}
			err = cleanupSupersededPRs(context.Background(), client, "owner", "repo", base, "0.100.0")
			wantError := name == "page error" || name == "retry" || name == "comment failure"
			if (err != nil) != wantError {
				t.Fatalf("unexpected error: %v", err)
			}
			var want []string
			switch name {
			case "success", "retry":
				want = []string{"comment:11", "close:11", "comment:12", "close:12"}
			case "comment failure":
				want = []string{"comment:11", "comment:12", "close:12"}
			case "retargeted":
				want = []string{"comment:12", "close:12"}
			}
			if !reflect.DeepEqual(writes, want) {
				t.Fatalf("writes = %v, want %v", writes, want)
			}
			if name == "retry" {
				writes = nil
				if err := cleanupSupersededPRs(context.Background(), client, "owner", "repo", base, "0.100.0"); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(writes, []string{"close:11"}) || !closed[11] || !closed[12] {
					t.Fatalf("retry writes = %v, closed = %v", writes, closed)
				}
			}
		})
	}
}
