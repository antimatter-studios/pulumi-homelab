package homelab

import (
	"context"
	"reflect"
	"sort"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

// The TS diff (src/resources/git.ts at 679d04c^) named both path and url as replaced when either
// changed, and deleted first (#157).
func TestGitCheckoutDiffReplaceKeys(t *testing.T) {
	base := GitCheckoutArgs{URL: gitURL, Path: "/srv/widget", Commit: gitSHA}
	state := GitCheckoutState{URL: base.URL, Path: base.Path, Commit: base.Commit, Head: base.Commit}
	cases := []struct {
		name     string
		mutate   func(*GitCheckoutArgs)
		replaces []string
	}{
		{"url", func(a *GitCheckoutArgs) { a.URL = "https://github.com/example/other.git" }, []string{"path", "url"}},
		{"path", func(a *GitCheckoutArgs) { a.Path = "/srv/other" }, []string{"path", "url"}},
		{"both", func(a *GitCheckoutArgs) { a.URL = "https://github.com/example/other.git"; a.Path = "/srv/other" }, []string{"path", "url"}},
		{"commit", func(a *GitCheckoutArgs) { a.Commit = gitOther }, nil},
		{"nothing", func(*GitCheckoutArgs) {}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := base
			c.mutate(&args)
			resp, err := GitCheckout{}.Diff(context.Background(), infer.DiffRequest[GitCheckoutArgs, GitCheckoutState]{
				ID: state.Path, Inputs: args, State: state,
			})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for k, d := range resp.DetailedDiff {
				if d.Kind == p.UpdateReplace {
					got = append(got, k)
				}
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, c.replaces) {
				t.Errorf("replace keys = %v, want %v", got, c.replaces)
			}
			if !resp.DeleteBeforeReplace {
				t.Error("DeleteBeforeReplace = false, want true")
			}
		})
	}
}
