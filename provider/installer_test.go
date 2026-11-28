package homelab

import (
	"context"
	"reflect"
	"sort"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

// Ported from src/resources/installer.test.ts: running a vendor installer as the account.
func TestAsAccount(t *testing.T) {
	t.Run("starts from the account's own home, not the caller's directory", func(t *testing.T) {
		command := asAccount("t3code", "/mnt/storage/t3code", "curl -fsSL https://example.com/install.sh | bash")
		for _, part := range []string{"runuser -u 't3code'", `cd "$HOME" && curl`, "HOME='/mnt/storage/t3code'"} {
			if !strings.Contains(command, part) {
				t.Errorf("%q does not contain %q", command, part)
			}
		}
	})
	t.Run("is exactly the TypeScript command", func(t *testing.T) {
		want := `runuser -u 'svc' -- env HOME='/home/svc' PATH='/home/svc/.local/bin:/usr/local/bin:/usr/bin:/bin' bash -c 'cd "$HOME" && x'`
		if got := asAccount("svc", "/home/svc", "x"); got != want {
			t.Fatalf("got %s", got)
		}
	})
}

// The TypeScript diff: a change to account or bin replaces, names both as the replace keys, and
// creates the new install before the old one is dropped (antimatter-studios/pulumi-homelab#158).
func TestOfficialInstallDiffReplaceKeys(t *testing.T) {
	str := func(s string) *string { return &s }
	args := func() OfficialInstallArgs {
		return OfficialInstallArgs{Account: "t3code", Home: str("/home/t3code"), Installer: str("https://x/install.sh"), Bin: "claude"}
	}
	for _, tc := range []struct {
		field    string
		mutate   func(*OfficialInstallArgs)
		replaces []string
	}{
		{"account", func(a *OfficialInstallArgs) { a.Account = "chris" }, []string{"account", "bin"}},
		{"bin", func(a *OfficialInstallArgs) { a.Bin = "codex" }, []string{"account", "bin"}},
		{"account and bin", func(a *OfficialInstallArgs) { a.Account, a.Bin = "chris", "codex" }, []string{"account", "bin"}},
		{"home", func(a *OfficialInstallArgs) { a.Home = str("/srv/t3code") }, nil},
		{"installer", func(a *OfficialInstallArgs) { a.Installer = str("https://y/install.sh") }, nil},
	} {
		t.Run(tc.field, func(t *testing.T) {
			old := args()
			state := OfficialInstallState{Account: old.Account, Home: old.Home, Installer: old.Installer, Bin: old.Bin}
			in := args()
			tc.mutate(&in)
			d, err := OfficialInstall{}.Diff(context.Background(), infer.DiffRequest[OfficialInstallArgs, OfficialInstallState]{State: state, Inputs: in})
			if err != nil {
				t.Fatal(err)
			}
			if !d.HasChanges {
				t.Fatal("no changes reported")
			}
			if d.DeleteBeforeReplace {
				t.Error("deleteBeforeReplace: the TypeScript creates the new install first")
			}
			var got []string
			for k, v := range d.DetailedDiff {
				if v.Kind == p.UpdateReplace || v.Kind == p.AddReplace || v.Kind == p.DeleteReplace {
					got = append(got, k)
				}
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, tc.replaces) {
				t.Errorf("replace keys %v, want %v (detailed diff %v)", got, tc.replaces, d.DetailedDiff)
			}
		})
	}
}
