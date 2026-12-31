package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/go-github/v93/github"
)

const updateTitlePrefix = "[hugo-updater] Update Hugo to version "

// updaterPRVersion recognizes only open, non-draft updates created by this
// authenticated account, in the intended repository and base branch.
func updaterPRVersion(pr *github.PullRequest, repository, branch string, userID int64) (string, bool) {
	v, ok := strings.CutPrefix(pr.GetTitle(), updateTitlePrefix)
	return v, ok && v != "" && userID != 0 &&
		pr.GetUser().GetID() == userID && pr.GetNumber() > 0 &&
		pr.GetState() == "open" && !pr.GetDraft() &&
		strings.EqualFold(pr.GetHead().GetRepo().GetFullName(), repository) &&
		strings.EqualFold(pr.GetBase().GetRepo().GetFullName(), repository) &&
		pr.GetBase().GetRef() == branch && pr.GetHead().GetRef() == getCommitBranch(v)
}

func cleanupSupersededPRs(ctx context.Context, client *github.Client, owner, repo, branch, latest string) error {
	user, _, err := client.Users.Get(ctx, "")
	if err != nil {
		return fmt.Errorf("identify updater account: %w", err)
	}
	userID := user.GetID()
	if userID == 0 {
		return errors.New("cannot identify updater account")
	}

	// Collect the complete list before closing PRs, which changes pagination.
	opts := &github.PullRequestListOptions{State: "open", Base: branch, ListOptions: github.ListOptions{PerPage: 100}}
	var replacement int
	var older []int
	for {
		prs, response, err := client.PullRequests.List(ctx, owner, repo, opts)
		if err != nil {
			return err
		}
		for _, pr := range prs {
			v, ok := updaterPRVersion(pr, owner+"/"+repo, branch, userID)
			if !ok {
				continue
			}
			if v == latest {
				replacement = pr.GetNumber()
			} else if isNewVersion(latest, v) {
				older = append(older, pr.GetNumber())
			}
		}
		if response.NextPage == 0 {
			break
		}
		opts.Page = response.NextPage
	}
	// A branch alone is not evidence that a replacement PR exists.
	if replacement == 0 || len(older) == 0 {
		return nil
	}
	current, _, err := client.PullRequests.Get(ctx, owner, repo, replacement)
	if err != nil {
		return err
	}
	if v, ok := updaterPRVersion(current, owner+"/"+repo, branch, userID); !ok || v != latest {
		return nil
	}

	var failures []error
	for _, number := range older {
		pr, _, err := client.PullRequests.Get(ctx, owner, repo, number)
		if err == nil {
			v, ok := updaterPRVersion(pr, owner+"/"+repo, branch, userID)
			if !ok || !isNewVersion(latest, v) {
				continue
			}
			// A failed close can be retried on the next scheduled run.
			err = commentOnce(ctx, client, owner, repo, number, userID, fmt.Sprintf("Superseded by #%d.", replacement))
			if err == nil {
				_, _, err = client.PullRequests.Edit(ctx, owner, repo, number, &github.PullRequest{State: github.Ptr("closed")})
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("PR #%d: %w", number, err))
		}
	}
	return errors.Join(failures...)
}

func commentOnce(ctx context.Context, client *github.Client, owner, repo string, number int, userID int64, body string) error {
	opts := &github.IssueListCommentsOptions{ListOptions: github.ListOptions{PerPage: 100}}
	for {
		comments, response, err := client.Issues.ListComments(ctx, owner, repo, number, opts)
		if err != nil {
			return err
		}
		for _, comment := range comments {
			if comment.GetUser().GetID() == userID && comment.GetBody() == body {
				return nil
			}
		}
		if response.NextPage == 0 {
			break
		}
		opts.Page = response.NextPage
	}
	_, _, err := client.Issues.CreateComment(ctx, owner, repo, number, github.IssueCommentRequest{Body: body})
	return err
}
