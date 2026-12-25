package vcs

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

type fakeCall struct {
	name, out string
	args      []string
	err       error
}
type fakeRunner struct {
	t     *testing.T
	calls []fakeCall
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.t.Helper()
	if len(f.calls) == 0 {
		f.t.Fatalf("unexpected call: %s %v", name, args)
	}
	c := f.calls[0]
	f.calls = f.calls[1:]
	if name != c.name || !reflect.DeepEqual(args, c.args) {
		f.t.Fatalf("call = %s %v, want %s %v", name, args, c.name, c.args)
	}
	return []byte(c.out), c.err
}

func TestGitResolution(t *testing.T) {
	for _, tc := range []struct {
		name, dir, output, want string
		args                    []string
		err                     error
		resolve                 func(context.Context, command.Runner, string) string
	}{
		{"head trims output", "repo", " abc\n", "abc", []string{"-C", "repo", "rev-parse", "HEAD"}, nil, ResolveHead},
		{"head failure is empty", "", "", "", []string{"rev-parse", "HEAD"}, errors.New("failed"), ResolveHead},
		{"detached branch", "", "HEAD\n", "", []string{"rev-parse", "--abbrev-ref", "HEAD"}, nil, ResolveBranch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{t, []fakeCall{{"git", tc.output, tc.args, tc.err}}}
			if got := tc.resolve(context.Background(), r, tc.dir); got != tc.want {
				t.Fatalf("result = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNormalizeRepoRef(t *testing.T) {
	for _, tc := range []struct{ remote, host, repo, slug string }{
		{" https://github.com/Owner/Repo.git ", "github.com/owner/repo", "owner/repo", ""},
		{"git@github.com:Owner/Repo.git", "github.com/owner/repo", "owner/repo", "Owner/Repo"},
	} {
		t.Run(tc.remote, func(t *testing.T) {
			h, r := NormalizeRepoRef(tc.remote)
			if h != tc.host || r != tc.repo || GitHubSlug(tc.remote) != tc.slug {
				t.Fatalf("got %q, %q, %q", h, r, GitHubSlug(tc.remote))
			}
		})
	}
}

func TestResolveBaseSHA(t *testing.T) {
	for _, tc := range []struct {
		name, merge, resolved, want string
		mergeErr                    error
	}{
		{"merge base", " base\n", "", "base", nil},
		{"ref fallback", "", " ref\n", "ref", errors.New("no merge base")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := []fakeCall{{"git", tc.merge, []string{"merge-base", "base", "head"}, tc.mergeErr}}
			if tc.mergeErr != nil || tc.merge == "" {
				calls = append(calls, fakeCall{"git", tc.resolved, []string{"rev-parse", "--verify", "base"}, nil})
			}
			r := &fakeRunner{t, calls}
			got, err := ResolveBaseSHA(context.Background(), r, "", "base", "head")
			if got != tc.want || err != nil {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestPRViewAndList(t *testing.T) {
	for _, tc := range []struct {
		name, query, output string
		calls               []fakeCall
	}{
		{"view resolves repo", "view", `{"number":7}`, []fakeCall{
			{"git", "git@github.com:owner/project.git\n", []string{"-C", "repo", "remote", "get-url", "origin"}, nil},
			{"gh", `{"number":7}`, []string{"pr", "view", "7", "--json", "number,url", "--repo", "owner/project"}, nil},
		}},
		{"list preserves filters", "list", "0\n", []fakeCall{{"gh", "0\n", []string{"pr", "list", "--repo", "owner/project", "--state", "open", "--json", "number"}, nil}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{t, tc.calls}
			var out []byte
			var err error
			if tc.query == "view" {
				out, err = PRView(context.Background(), r, "repo", "7", "", "number,url")
			} else {
				out, err = PRList(context.Background(), r, "owner/project", "--state", "open", "--json", "number")
			}
			if err != nil || string(out) != tc.output {
				t.Fatalf("got %q, %v", out, err)
			}
		})
	}
}
