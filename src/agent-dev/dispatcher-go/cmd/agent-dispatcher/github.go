package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

// A variable only so tests can substitute a local fake; never configured.
var ghPath = "/usr/local/lib/agent-dev/auth-bin/gh"

func decimal(n int64) string { return strconv.FormatInt(n, 10) }

type github struct {
	p     Policy
	stats *transportStats
	dir   string // canonical managed grant state, required for delegated writes
}

func (g github) call(ctx context.Context, purpose string, input []byte, out any, args ...string) error {
	if len(args) < 3 || args[0] != "--method" || (args[1] != "GET" && args[1] != "POST" && args[1] != "PATCH") {
		return errors.New("unsupported API method")
	}
	method := args[1]
	// Each fixed callsite selects its least-privilege scope explicitly.
	// The auth wrapper rejects incompatible purpose/method combinations.
	return withReadRetry(ctx, method, g.stats, func(parent context.Context) error {
		callCtx, cancel := context.WithTimeout(parent, apiCallBudget)
		defer cancel()
		start := time.Now()
		data, code, err := runCommandExitWithNotice(callCtx, apiCallBudget, 16<<20, g.p.Workspace, dispatcherTransportEnv(purpose), input, ghPath, g.stats.recordRevocation,
			append([]string{"api", "--hostname", "github.com"}, args...)...)
		if err != nil || code != 0 {
			return transportCallFailure(method, err, code, callCtx.Err(), time.Since(start))
		}
		if err := decodeJSON(data, out); err != nil {
			return transportCallFailure(method, nil, 0, nil, time.Since(start))
		}
		return nil
	})
}

func (g github) verify(ctx context.Context) error {
	return g.verifyScope(ctx, true)
}

// Explicit readback needs repository-scoped read access, not an effective
// write-permission probe. Execution keeps the original full preflight.
func (g github) verifyScope(ctx context.Context, write bool) error {
	p := g.p
	if os.Getenv("AGENT_GITHUB_PROFILE") != "dispatcher" ||
		os.Getenv("AGENT_GITHUB_REPOSITORY") != p.Repo ||
		os.Getenv("AGENT_GITHUB_BOT_ID") != decimal(p.Publisher) ||
		!strings.HasSuffix(os.Getenv("AGENT_GITHUB_BOT_LOGIN"), "[bot]") {
		return errors.New("dedicated App session required")
	}
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"} {
		if os.Getenv(k) != "" {
			return errors.New("ambient token denied")
		}
	}
	// Require the scoped-helper contract even for validation-only sessions.
	// Never fall back to an older helper or an unscoped token.
	if write {
		if hasPublication(p) {
			if err := verifyPublicationPermissions(ctx, p); err != nil {
				return err
			}
		} else if err := verifyCommentPermissions(ctx, p); err != nil {
			return err
		}
	}
	var scope struct {
		Count int `json:"total_count"`
		Repos []struct {
			Name string `json:"full_name"`
		} `json:"repositories"`
	}
	if err := g.call(ctx, "metadata-read", nil, &scope, "--method", "GET", "installation/repositories?per_page=100"); err != nil {
		return err
	}
	if scope.Count != 1 || len(scope.Repos) != 1 || scope.Repos[0].Name != p.Repo {
		return errors.New("installation scope mismatch")
	}
	return nil
}

func (g github) comments(ctx context.Context) ([]Comment, error) {
	var pages [][]Comment
	if err := g.call(ctx, "issues-read", nil, &pages, "--method", "GET", "--paginate", "--slurp",
		"repos/"+g.p.Repo+"/issues/"+decimal(g.p.Issue)+"/comments?per_page=100"); err != nil {
		return nil, err
	}
	if pages == nil {
		return nil, errors.New("invalid comment list")
	}
	var all []Comment
	for _, page := range pages {
		all = append(all, page...)
	}
	return all, nil
}

func (g github) fetch(ctx context.Context, id int64) (Comment, error) {
	var c Comment
	err := g.call(ctx, "issues-read", nil, &c, "--method", "GET", "repos/"+g.p.Repo+"/issues/comments/"+decimal(id))
	return c, err
}

func (g github) post(ctx context.Context, body string) (Comment, error) {
	var c Comment
	data, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return c, err
	}
	err = g.call(ctx, "api-comment", data, &c, "--method", "POST", "repos/"+g.p.Repo+"/issues/"+decimal(g.p.Issue)+"/comments", "--input", "-")
	return c, err
}

type remote interface {
	comments(context.Context) ([]Comment, error)
	fetch(context.Context, int64) (Comment, error)
	post(context.Context, string) (Comment, error)
}
