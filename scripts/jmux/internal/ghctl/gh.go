// Package ghctl talks to GitHub through the go-gh SDK, reusing gh's auth.
package ghctl

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
)

const (
	previewTimeout = 5 * time.Second
	queryTimeout   = 15 * time.Second
)

// PR is the subset of fields the review flow needs.
type PR struct {
	Number      int
	Title       string
	IsDraft     bool
	HeadRefName string
	BaseRefName string
	Author      struct {
		Login string
	}
}

// SearchResult is a cross-repo PR from search.
type SearchResult struct {
	Number      int
	Title       string
	IsDraft     bool
	HeadRefName string
	BaseRefName string
	Repository  struct {
		NameWithOwner string
	}
	Author struct {
		Login string
	}
	// Owner is the human driving a bot-authored PR; "" for human authors.
	Owner string
	// Mine marks a PR you wrote, or a bot-authored one you drive or are assigned.
	Mine bool
}

// Available reports whether the gh CLI is on PATH.
func Available() bool {
	_, err := exec.LookPath("gh")
	return err == nil
}

var (
	clientOnce sync.Once
	client     *api.RESTClient
	clientErr  error
)

func rest() (*api.RESTClient, error) {
	clientOnce.Do(func() { client, clientErr = api.DefaultRESTClient() })
	return client, clientErr
}

func get(path string, out any) error {
	cl, err := rest()
	if err != nil {
		return fmt.Errorf("github client: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	if err := cl.DoWithContext(ctx, "GET", path, nil, out); err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	return nil
}

type pull struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Draft  bool   `json:"draft"`
	Head   struct {
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (p pull) toPR() PR {
	pr := PR{Number: p.Number, Title: p.Title, IsDraft: p.Draft, HeadRefName: p.Head.Ref, BaseRefName: p.Base.Ref}
	pr.Author.Login = p.User.Login
	return pr
}

// GetPR returns a single PR by number.
func GetPR(slug string, num int) (PR, error) {
	var p pull
	if err := get(fmt.Sprintf("repos/%s/pulls/%d", slug, num), &p); err != nil {
		return PR{}, err
	}
	return p.toPR(), nil
}

// HeadRef resolves a PR's head branch.
func HeadRef(slug string, num int) (string, error) {
	p, err := GetPR(slug, num)
	if err != nil {
		return "", err
	}
	return p.HeadRefName, nil
}

// searchMyPRsQuery aliases the three review-queue searches into one round trip.
const searchMyPRsQuery = `
query($reviewRequested: String!, $assigned: String!, $authored: String!) {
  viewer { login }
  reviewRequested: search(query: $reviewRequested, type: ISSUE, first: 100) { nodes { ...prFields } }
  assigned:        search(query: $assigned,        type: ISSUE, first: 100) { nodes { ...prFields } }
  authored:        search(query: $authored,        type: ISSUE, first: 100) { nodes { ...prFields } }
}` + prFieldsFragment

const searchRepoQuery = `
query($prs: String!) {
  viewer { login }
  prs: search(query: $prs, type: ISSUE, first: 100) { nodes { ...prFields } }
}` + prFieldsFragment

const prFieldsFragment = `
fragment prFields on PullRequest {
  number
  title
  isDraft
  headRefName
  baseRefName
  author { login __typename }
  repository { nameWithOwner }
  assignees(first: 10) { nodes { login } }
  timelineItems(last: 5, itemTypes: [REVIEW_REQUESTED_EVENT, READY_FOR_REVIEW_EVENT]) {
    nodes {
      ... on ReviewRequestedEvent { actor { login __typename } }
      ... on ReadyForReviewEvent { actor { login __typename } }
    }
  }
}`

type prSearchBlock struct {
	Nodes []prSearchNode `json:"nodes"`
}

type prSearchNode struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	IsDraft     bool   `json:"isDraft"`
	HeadRefName string `json:"headRefName"`
	BaseRefName string `json:"baseRefName"`
	Author      actor  `json:"author"`
	Repository  struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Assignees struct {
		Nodes []struct {
			Login string `json:"login"`
		} `json:"nodes"`
	} `json:"assignees"`
	TimelineItems struct {
		Nodes []struct {
			Actor actor `json:"actor"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

type actor struct {
	Login    string `json:"login"`
	Typename string `json:"__typename"`
}

// owner is the newest human to request review on or ready a bot-authored PR,
// else its first assignee. Bot actors are skipped: CODEOWNERS requests come
// from the bot itself.
func (n prSearchNode) owner() string {
	if n.Author.Typename != "Bot" {
		return ""
	}
	for i := len(n.TimelineItems.Nodes) - 1; i >= 0; i-- {
		if a := n.TimelineItems.Nodes[i].Actor; a.Login != "" && a.Typename != "Bot" {
			return a.Login
		}
	}
	if len(n.Assignees.Nodes) > 0 {
		return n.Assignees.Nodes[0].Login
	}
	return ""
}

func (n prSearchNode) mine(viewer string) bool {
	if viewer == "" {
		return false
	}
	if n.Author.Login == viewer {
		return true
	}
	if n.Author.Typename != "Bot" {
		return false
	}
	if n.owner() == viewer {
		return true
	}
	for _, a := range n.Assignees.Nodes {
		if a.Login == viewer {
			return true
		}
	}
	return false
}

var (
	gqlOnce sync.Once
	gql     *api.GraphQLClient
	gqlErr  error
)

func graphqlClient() (*api.GraphQLClient, error) {
	gqlOnce.Do(func() { gql, gqlErr = api.DefaultGraphQLClient() })
	return gql, gqlErr
}

// SearchMyPRs returns open PRs that request your review, are assigned to you,
// or you authored, in that priority order.
func SearchMyPRs(orgs []string) ([]SearchResult, error) {
	scope := orgQualifier(orgs)
	return searchPRs(searchMyPRsQuery, map[string]string{
		"reviewRequested": "is:pr is:open review-requested:@me" + scope,
		"assigned":        "is:pr is:open assignee:@me" + scope,
		"authored":        "is:pr is:open author:@me" + scope,
	}, "reviewRequested", "assigned", "authored")
}

// ListPRs returns the open PRs for the owner/repo slug, newest first.
func ListPRs(slug string) ([]SearchResult, error) {
	return searchPRs(searchRepoQuery, map[string]string{
		"prs": "is:pr is:open sort:created-desc repo:" + slug,
	}, "prs")
}

// searchPRs runs an aliased search query and flattens the blocks in order,
// deduping PRs seen under an earlier alias.
func searchPRs(query string, searches map[string]string, order ...string) ([]SearchResult, error) {
	cl, err := graphqlClient()
	if err != nil {
		return nil, fmt.Errorf("github client: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()

	variables := make(map[string]any, len(searches))
	for alias, q := range searches {
		variables[alias] = q
	}
	raw := map[string]json.RawMessage{}
	if err := cl.DoWithContext(ctx, query, variables, &raw); err != nil {
		return nil, fmt.Errorf("search PRs: %w", err)
	}
	var viewer actor
	if err := json.Unmarshal(raw["viewer"], &viewer); err != nil {
		return nil, fmt.Errorf("decoding viewer: %w", err)
	}

	seen := map[string]bool{}
	var out []SearchResult
	for _, alias := range order {
		var block prSearchBlock
		if err := json.Unmarshal(raw[alias], &block); err != nil {
			return nil, fmt.Errorf("decoding search results: %w", err)
		}
		for _, n := range block.Nodes {
			if n.Number == 0 {
				continue
			}
			key := n.Repository.NameWithOwner + "#" + strconv.Itoa(n.Number)
			if seen[key] {
				continue
			}
			seen[key] = true
			var r SearchResult
			r.Number, r.Title, r.IsDraft, r.HeadRefName, r.BaseRefName = n.Number, n.Title, n.IsDraft, n.HeadRefName, n.BaseRefName
			r.Author.Login = n.Author.Login
			r.Owner = n.owner()
			r.Mine = n.mine(viewer.Login)
			r.Repository.NameWithOwner = n.Repository.NameWithOwner
			out = append(out, r)
		}
	}
	return out, nil
}

// orgQualifier builds the " org:a org:b" suffix; GitHub ORs repeated org qualifiers.
func orgQualifier(orgs []string) string {
	var b strings.Builder
	for _, o := range orgs {
		b.WriteString(" org:")
		b.WriteString(o)
	}
	return b.String()
}

// ViewRepo renders `gh pr view --comments` for the preview.
func ViewRepo(slug string, num int) string {
	ctx, cancel := context.WithTimeout(context.Background(), previewTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", strconv.Itoa(num), "--repo", slug, "--comments")
	width := os.Getenv("FZF_PREVIEW_COLUMNS")
	if width == "" {
		width = "80"
	}
	cmd.Env = append(os.Environ(), "GH_FORCE_TTY="+width)
	out, _ := cmd.CombinedOutput()
	return string(out)
}
