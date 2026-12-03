package homelab

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/blang/semver"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi-go-provider/integration"

	"github.com/antimatter-studios/pulumi-homelab/provider/bootconfig"
	"github.com/antimatter-studios/pulumi-homelab/provider/journald"
)

// The diff and replace rules of every resource type (#35): for each input, whether changing it
// alone replaces the resource and under which property names, and whether the replacement deletes
// the old one first. The expectations are the TypeScript library's diffs (git 679d04c^,
// src/resources/*.ts), the parity reference; a row where the Go disagrees names the issue that
// records the gap and is skipped until it is closed.

// replaceRow is one input of a type: mutate changes only that input, replaces are the properties
// the TypeScript named as replaced (nil: an in-place change or none at all).
type replaceRow[A any] struct {
	field    string
	mutate   func(*A)
	replaces []string
	issue    int
	// dbr overrides the type's deleteBeforeReplace for this row, where Go differs on purpose
	dbr *bool
}

// replaceCase is a type's rules: args are inputs that match state, so only the mutated input
// differs; dbr is the TypeScript's deleteBeforeReplace for the type.
type replaceCase[A, S any] struct {
	typ   string
	diff  func(context.Context, infer.DiffRequest[A, S]) (p.DiffResponse, error)
	args  func() A
	state func(t *testing.T, a A) S
	dbr   bool
	rows  []replaceRow[A]
}

type replaceRules interface {
	name() string
	inputs() []string
	run(t *testing.T)
}

func (c replaceCase[A, S]) name() string { return c.typ }

func (c replaceCase[A, S]) inputs() []string { return pulumiFields(reflect.TypeFor[A]()) }

func (c replaceCase[A, S]) run(t *testing.T) {
	t.Helper()
	rows := map[string]bool{}
	for _, r := range c.rows {
		rows[r.field] = true
	}
	for _, f := range c.inputs() {
		if !rows[f] {
			t.Errorf("%s: no row for input %q", c.typ, f)
		}
	}
	base := c.args()
	state := c.state(t, base)
	if d, err := c.diff(t.Context(), infer.DiffRequest[A, S]{ID: "id", State: state, Inputs: base}); err != nil || len(replaceKeys(d)) > 0 {
		t.Fatalf("%s: the base inputs already diff as a replacement: %+v %v", c.typ, d, err)
	}
	for _, r := range c.rows {
		t.Run(r.field, func(t *testing.T) {
			if !slices.Contains(c.inputs(), r.field) {
				t.Fatalf("%s has no input %q", c.typ, r.field)
			}
			if r.issue != 0 {
				t.Skipf("Go differs from the TypeScript: antimatter-studios/pulumi-homelab#%d", r.issue)
			}
			a := c.args()
			r.mutate(&a)
			if reflect.DeepEqual(a, base) {
				t.Fatalf("the mutation of %s changed nothing", r.field)
			}
			d, err := c.diff(t.Context(), infer.DiffRequest[A, S]{ID: "id", State: state, Inputs: a})
			if err != nil {
				t.Fatalf("diff: %v", err)
			}
			got := replaceKeys(d)
			slices.Sort(got)
			want := slices.Clone(r.replaces)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("changing %s replaces %v, want %v (%+v)", r.field, got, want, d)
			}
			if len(want) > 0 && !d.HasChanges {
				t.Errorf("a replacement without HasChanges: %+v", d)
			}
			dbr := c.dbr
			if r.dbr != nil {
				dbr = *r.dbr
			}
			if d.DeleteBeforeReplace != dbr {
				t.Errorf("DeleteBeforeReplace %v, want %v", d.DeleteBeforeReplace, dbr)
			}
		})
	}
}

// pulumiFields are the input names of an args struct.
func pulumiFields(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("pulumi"), ",")
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

func ptr[T any](v T) *T { return &v }

// stateOf adapts a state builder that cannot fail.
func stateOf[A, S any](f func(A) S) func(*testing.T, A) S {
	return func(_ *testing.T, a A) S { return f(a) }
}

func replaceCases() []replaceRules {
	return []replaceRules{
		replaceCase[GroupArgs, GroupState]{
			typ: "Group", diff: Group{}.Diff, dbr: true,
			args:  func() GroupArgs { return GroupArgs{Name: "media", Gid: ptr(2000)} },
			state: stateOf(func(a GroupArgs) GroupState { return GroupState{Name: a.Name, Gid: *a.Gid} }),
			rows: []replaceRow[GroupArgs]{
				{field: "name", mutate: func(a *GroupArgs) { a.Name = "video" }, replaces: []string{"name"}},
				{field: "gid", mutate: func(a *GroupArgs) { a.Gid = ptr(2001) }},
				{field: "renumber", mutate: func(a *GroupArgs) { a.Renumber = ptr(true) }},
			},
		},
		replaceCase[AptPackageArgs, AptPackageState]{
			typ: "AptPackage", diff: AptPackage{}.Diff, dbr: false,
			args:  func() AptPackageArgs { return AptPackageArgs{Name: "curl"} },
			state: stateOf(func(a AptPackageArgs) AptPackageState { return AptPackageState{Name: a.Name, Manual: true} }),
			rows: []replaceRow[AptPackageArgs]{
				{field: "name", mutate: func(a *AptPackageArgs) { a.Name = "wget" }, replaces: []string{"name"}},
				{field: "update", mutate: func(a *AptPackageArgs) { a.Update = ptr(true) }},
			},
		},
		replaceCase[AptPackagesArgs, AptPackagesState]{
			typ: "AptPackages", diff: AptPackages{}.Diff, dbr: false,
			args: func() AptPackagesArgs { return AptPackagesArgs{Present: []string{"curl"}} },
			state: stateOf(func(a AptPackagesArgs) AptPackagesState {
				return AptPackagesState{Present: a.Present, Installed: map[string]string{"curl": "8"}}
			}),
			rows: []replaceRow[AptPackagesArgs]{
				{field: "present", mutate: func(a *AptPackagesArgs) { a.Present = []string{"curl", "wget"} }},
				{field: "absent", mutate: func(a *AptPackagesArgs) { a.Absent = []string{"telnet"} }},
				{field: "names", mutate: func(a *AptPackagesArgs) { a.Present, a.Names = nil, []string{"curl"} }},
				{field: "update", mutate: func(a *AptPackagesArgs) { a.Update = ptr(true) }},
			},
		},
		replaceCase[DebPackageArgs, DebPackageState]{
			typ: "DebPackage", diff: DebPackage{}.Diff, dbr: false,
			args: func() DebPackageArgs { return DebPackageArgs{Name: "tool", URL: "https://x/tool.deb", Sha256: "aa"} },
			state: stateOf(func(a DebPackageArgs) DebPackageState {
				return DebPackageState{Name: a.Name, URL: a.URL, Sha256: a.Sha256}
			}),
			rows: []replaceRow[DebPackageArgs]{
				{field: "name", mutate: func(a *DebPackageArgs) { a.Name = "other" }, replaces: []string{"name"}},
				{field: "url", mutate: func(a *DebPackageArgs) { a.URL = "https://y/tool.deb" }},
				{field: "sha256", mutate: func(a *DebPackageArgs) { a.Sha256 = "bb" }},
			},
		},
		replaceCase[ArchiveArgs, ArchiveState]{
			typ: "Archive", diff: Archive{}.Diff, dbr: false,
			args: func() ArchiveArgs {
				return ArchiveArgs{Name: "tool", URL: ptr("https://x/tool.tar.gz"), Sha256: ptr("aa"), Prefix: "/opt/tool"}
			},
			state: func(t *testing.T, a ArchiveArgs) ArchiveState {
				r, err := resolveArchiveArgs(a)
				if err != nil {
					t.Fatal(err)
				}
				return r.state(probe{Owner: r.Owner, Group: r.Group})
			},
			rows: []replaceRow[ArchiveArgs]{
				{field: "createOnly", mutate: func(a *ArchiveArgs) { a.CreateOnly = ptr(false) }},
				{field: "name", mutate: func(a *ArchiveArgs) { a.Name = "other" }},
				{field: "url", mutate: func(a *ArchiveArgs) { a.URL = ptr("https://y/tool.tar.gz") }},
				{field: "sha256", mutate: func(a *ArchiveArgs) { a.Sha256 = ptr("bb") }},
				{field: "prefix", mutate: func(a *ArchiveArgs) { a.Prefix = "/opt/other" }, replaces: []string{"prefix"}},
				{field: "link", mutate: func(a *ArchiveArgs) { a.Link = ptr("/usr/local/bin/tool") }},
				{field: "binary", mutate: func(a *ArchiveArgs) { a.Binary = ptr("bin/tool") }},
				{field: "healthCommand", mutate: func(a *ArchiveArgs) { a.HealthCommand = ptr("tool --help") }},
				{field: "versionCommand", mutate: func(a *ArchiveArgs) { a.VersionCommand = ptr("tool --version") }},
				{field: "versionPattern", mutate: func(a *ArchiveArgs) { a.VersionPattern = ptr("v(.*)") }},
				{field: "owner", mutate: func(a *ArchiveArgs) { a.Owner = ptr("chris") }},
				{field: "group", mutate: func(a *ArchiveArgs) { a.Group = ptr("chris") }},
				{field: "strip", mutate: func(a *ArchiveArgs) { a.Strip = ptr(1) }},
				{field: "format", mutate: func(a *ArchiveArgs) { a.Format = ptr("zip") }},
			},
		},
		replaceCase[OfficialInstallArgs, OfficialInstallState]{
			typ: "OfficialInstall", diff: OfficialInstall{}.Diff, dbr: false,
			args: func() OfficialInstallArgs {
				return OfficialInstallArgs{Account: "t3code", Home: ptr("/home/t3code"), Installer: ptr("https://x/install.sh"), Bin: "claude"}
			},
			state: stateOf(func(a OfficialInstallArgs) OfficialInstallState {
				return OfficialInstallState{Account: a.Account, Home: a.Home, Installer: a.Installer, Bin: a.Bin}
			}),
			rows: []replaceRow[OfficialInstallArgs]{
				{field: "createOnly", mutate: func(a *OfficialInstallArgs) { a.CreateOnly = ptr(false) }},
				{field: "account", mutate: func(a *OfficialInstallArgs) { a.Account = "chris" }, replaces: []string{"account", "bin"}},
				{field: "home", mutate: func(a *OfficialInstallArgs) { a.Home = ptr("/srv/t3code") }},
				{field: "installer", mutate: func(a *OfficialInstallArgs) { a.Installer = ptr("https://y/install.sh") }},
				{field: "bin", mutate: func(a *OfficialInstallArgs) { a.Bin = "codex" }, replaces: []string{"account", "bin"}},
			},
		},
		replaceCase[GitCheckoutArgs, GitCheckoutState]{
			typ: "GitCheckout", diff: GitCheckout{}.Diff, dbr: true,
			args: func() GitCheckoutArgs {
				return GitCheckoutArgs{URL: "https://x/repo.git", Path: "/srv/repo", Commit: strings.Repeat("a", 40)}
			},
			state: stateOf(func(a GitCheckoutArgs) GitCheckoutState {
				return GitCheckoutState{URL: a.URL, Path: a.Path, Commit: a.Commit, Head: a.Commit}
			}),
			rows: []replaceRow[GitCheckoutArgs]{
				{field: "url", mutate: func(a *GitCheckoutArgs) { a.URL = "https://y/repo.git" }, replaces: []string{"path", "url"}},
				{field: "path", mutate: func(a *GitCheckoutArgs) { a.Path = "/srv/other" }, replaces: []string{"path", "url"}},
				{field: "commit", mutate: func(a *GitCheckoutArgs) { a.Commit = strings.Repeat("b", 40) }},
			},
		},
		replaceCase[RcloneRemoteArgs, RcloneRemoteState]{
			typ: "RcloneRemote", diff: RcloneRemote{}.Diff, dbr: true,
			args: func() RcloneRemoteArgs { return RcloneRemoteArgs{Remote: "garage", Type: "s3"} },
			state: stateOf(func(a RcloneRemoteArgs) RcloneRemoteState {
				return RcloneRemoteState{Remote: a.Remote, Type: a.Type, Config: rcloneDefaultConfig}
			}),
			rows: []replaceRow[RcloneRemoteArgs]{
				{field: "remote", mutate: func(a *RcloneRemoteArgs) { a.Remote = "b2" }, replaces: []string{"remote"}},
				{field: "type", mutate: func(a *RcloneRemoteArgs) { a.Type = "b2" }},
				{field: "settings", mutate: func(a *RcloneRemoteArgs) { a.Settings = map[string]string{"region": "garage"} }},
				{field: "secrets", mutate: func(a *RcloneRemoteArgs) { a.Secrets = map[string]string{"secret_access_key": "x"} }},
				{field: "config", mutate: func(a *RcloneRemoteArgs) { a.Config = ptr("/home/chris/rclone.conf") }},
			},
		},
		replaceCase[PosixAclArgs, PosixAclState]{
			typ: "PosixAcl", diff: PosixAcl{}.Diff, dbr: true,
			args: func() PosixAclArgs {
				return PosixAclArgs{Path: "/srv/media", Entries: []AclEntryArgs{{Type: "user", Name: ptr("chris"), Perms: "rwx"}}}
			},
			state: func(t *testing.T, a PosixAclArgs) PosixAclState {
				r, err := resolveEntries(a.Path, a.Entries, a.DefaultEntries)
				if err != nil {
					t.Fatal(err)
				}
				return PosixAclState{Path: a.Path, Entries: r.Entries, DefaultEntries: r.DefaultEntries,
					Actual: []AclEntryActual{{Type: "user", Name: "chris", Perms: "rwx"}}}
			},
			rows: []replaceRow[PosixAclArgs]{
				{field: "path", mutate: func(a *PosixAclArgs) { a.Path = "/srv/other" }, replaces: []string{"path"}},
				{field: "entries", mutate: func(a *PosixAclArgs) { a.Entries[0].Perms = "r-x" }},
				{field: "defaultEntries", mutate: func(a *PosixAclArgs) {
					a.DefaultEntries = []AclEntryArgs{{Type: "user", Name: ptr("chris"), Perms: "rwx"}}
				}},
				{field: "normalise", mutate: func(a *PosixAclArgs) {
					a.Normalise = &AclNormaliseArgs{Group: "media", From: "rw-", To: "rwx"}
				}},
				{field: "owner", mutate: func(a *PosixAclArgs) { a.Owner = ptr("chris") }},
				{field: "group", mutate: func(a *PosixAclArgs) { a.Group = ptr("media") }},
				{field: "exact", mutate: func(a *PosixAclArgs) { a.Exact = ptr(true) }},
			},
		},
		replaceCase[SambaShareArgs, SambaShareState]{
			typ: "SambaShare", diff: SambaShare{}.Diff, dbr: true,
			args: func() SambaShareArgs { return SambaShareArgs{Share: "media", Path: "/srv/media"} },
			state: stateOf(func(a SambaShareArgs) SambaShareState {
				return SambaShareState{Share: a.Share, Path: a.Path, Actual: map[string]string{"path": a.Path}, Parses: true}
			}),
			rows: []replaceRow[SambaShareArgs]{
				{field: "share", mutate: func(a *SambaShareArgs) { a.Share = "music" }, replaces: []string{"share"}},
				{field: "path", mutate: func(a *SambaShareArgs) { a.Path = "/srv/music" }},
				{field: "settings", mutate: func(a *SambaShareArgs) { a.Settings = map[string]string{"read only": "no"} }},
				{field: "config", mutate: func(a *SambaShareArgs) { a.Config = ptr("/etc/samba/other.conf") }},
			},
		},
		replaceCase[SambaSettingArgs, SambaSettingState]{
			typ: "SambaSetting", diff: SambaSetting{}.Diff, dbr: true,
			args: func() SambaSettingArgs { return SambaSettingArgs{Share: "global", Key: "workgroup", Value: "HOME"} },
			state: stateOf(func(a SambaSettingArgs) SambaSettingState {
				return SambaSettingState{Share: a.Share, Key: a.Key, Value: a.Value, Actual: a.Value, Apply: ptr(orApply(a.Apply))}
			}),
			rows: []replaceRow[SambaSettingArgs]{
				{field: "share", mutate: func(a *SambaSettingArgs) { a.Share = "media" }, replaces: []string{"share", "key"}},
				{field: "key", mutate: func(a *SambaSettingArgs) { a.Key = "server string" }, replaces: []string{"share", "key"}},
				{field: "value", mutate: func(a *SambaSettingArgs) { a.Value = "WORK" }},
				{field: "apply", mutate: func(a *SambaSettingArgs) { a.Apply = ptr("restart") }},
				{field: "config", mutate: func(a *SambaSettingArgs) { a.Config = ptr("/etc/samba/other.conf") }},
			},
		},
		replaceCase[SambaUserArgs, SambaUserState]{
			typ: "SambaUser", diff: SambaUser{}.Diff, dbr: true,
			args: func() SambaUserArgs { return SambaUserArgs{Name: "chris", Password: "pw"} },
			state: stateOf(func(a SambaUserArgs) SambaUserState {
				return SambaUserState{Name: a.Name, Password: ptr(a.Password), Exists: true}
			}),
			rows: []replaceRow[SambaUserArgs]{
				{field: "name", mutate: func(a *SambaUserArgs) { a.Name = "alex" }, replaces: []string{"name"}},
				{field: "password", mutate: func(a *SambaUserArgs) { a.Password = "other" }},
			},
		},
		replaceCase[SshTunnelArgs, SshTunnelState]{
			typ: "SshTunnel", diff: SshTunnel{}.Diff, dbr: true,
			args: func() SshTunnelArgs {
				return SshTunnelArgs{To: "admin@s2.example.com", Identity: "/home/chris/.ssh/id", RunAs: "chris",
					Forwards: []TunnelForward{{Remote: 20022, Local: 22}}}
			},
			state: func(t *testing.T, a SshTunnelArgs) SshTunnelState {
				r, err := resolveTunnel(a)
				if err != nil {
					t.Fatal(err)
				}
				return SshTunnelState{To: r.To, Unit: r.Unit, File: tunnelUnit(r), Active: true, Running: r.Forwards}
			},
			rows: []replaceRow[SshTunnelArgs]{
				{field: "readOnlyHome", mutate: func(a *SshTunnelArgs) { a.ReadOnlyHome = ptr(true) }},
				{field: "to", mutate: func(a *SshTunnelArgs) { a.To = "admin@s3.example.com" }, replaces: []string{"to", "unit"}},
				{field: "port", mutate: func(a *SshTunnelArgs) { a.Port = ptr(2222) }},
				{field: "identity", mutate: func(a *SshTunnelArgs) { a.Identity = "/home/chris/.ssh/other" }},
				{field: "runAs", mutate: func(a *SshTunnelArgs) { a.RunAs = "t3code" }},
				{field: "forwards", mutate: func(a *SshTunnelArgs) { a.Forwards = []TunnelForward{{Remote: 20023, Local: 22}} }},
				{field: "restartSec", mutate: func(a *SshTunnelArgs) { a.RestartSec = ptr(30.0) }},
				// the unit is resolved under the old name, as the TypeScript did, so a new unit
				// input alone is not a replacement
				{field: "unit", mutate: func(a *SshTunnelArgs) { a.Unit = ptr("other-tunnel") }},
				{field: "directory", mutate: func(a *SshTunnelArgs) { a.Directory = ptr("/etc/systemd/user") }},
			},
		},
		replaceCase[SymlinkArgs, SymlinkState]{
			typ: "Symlink", diff: Symlink{}.Diff, dbr: true,
			args:  func() SymlinkArgs { return SymlinkArgs{Path: "/usr/local/bin/t3", Target: "/opt/t3/bin/t3"} },
			state: stateOf(func(a SymlinkArgs) SymlinkState { return SymlinkState{Path: a.Path, Target: a.Target} }),
			rows: []replaceRow[SymlinkArgs]{
				{field: "createOnly", mutate: func(a *SymlinkArgs) { a.CreateOnly = ptr(false) }},
				{field: "path", mutate: func(a *SymlinkArgs) { a.Path = "/usr/local/bin/other" }, replaces: []string{"path"}},
				{field: "target", mutate: func(a *SymlinkArgs) { a.Target = "/opt/other" }},
				{field: "acceptLauncherScript", mutate: func(a *SymlinkArgs) { a.AcceptLauncherScript = ptr(true) }},
			},
		},
		replaceCase[DirectoryArgs, DirectoryState]{
			typ: "Directory", diff: Directory{}.Diff, dbr: false,
			args: func() DirectoryArgs { return DirectoryArgs{Path: "/srv/media"} },
			state: func(t *testing.T, a DirectoryArgs) DirectoryState {
				s, err := wantedDirectory(a)
				if err != nil {
					t.Fatal(err)
				}
				return s
			},
			rows: []replaceRow[DirectoryArgs]{
				{field: "createOnly", mutate: func(a *DirectoryArgs) { a.CreateOnly = ptr(false) }},
				{field: "path", mutate: func(a *DirectoryArgs) { a.Path = "/srv/other" }, replaces: []string{"path"}},
				{field: "mode", mutate: func(a *DirectoryArgs) { a.Mode = ptr("0700") }},
				{field: "owner", mutate: func(a *DirectoryArgs) { a.Owner = ptr("chris") }},
				{field: "group", mutate: func(a *DirectoryArgs) { a.Group = ptr("chris") }},
				{field: "setgid", mutate: func(a *DirectoryArgs) { a.Setgid = ptr(true) }},
				{field: "sticky", mutate: func(a *DirectoryArgs) { a.Sticky = ptr(true) }},
			},
		},
		replaceCase[PreconditionArgs, PreconditionState]{
			typ: "Precondition", diff: Precondition{}.Diff, dbr: true,
			args:  func() PreconditionArgs { return PreconditionArgs{Check: "test -d /srv", Message: "no /srv"} },
			state: stateOf(preconditionState),
			rows: []replaceRow[PreconditionArgs]{
				{field: "check", mutate: func(a *PreconditionArgs) { a.Check = "test -d /mnt" }, replaces: []string{"check"}},
				{field: "message", mutate: func(a *PreconditionArgs) { a.Message = "no /mnt" }},
				{field: "root", mutate: func(a *PreconditionArgs) { a.Root = ptr(true) }},
			},
		},
		replaceCase[UserArgs, UserState]{
			typ: "User", diff: User{}.Diff, dbr: true,
			args: func() UserArgs { return UserArgs{Name: "t3code", Shell: "/bin/bash"} },
			state: stateOf(func(a UserArgs) UserState {
				return UserState{Name: a.Name, Shell: a.Shell, Home: "/home/" + a.Name}
			}),
			rows: []replaceRow[UserArgs]{
				{field: "createOnly", mutate: func(a *UserArgs) { a.CreateOnly = ptr(false) }},
				{field: "name", mutate: func(a *UserArgs) { a.Name = "codex" }, replaces: []string{"name"}},
				{field: "shell", mutate: func(a *UserArgs) { a.Shell = "/bin/sh" }},
				{field: "home", mutate: func(a *UserArgs) { a.Home = ptr("/srv/t3code") }},
				{field: "createHome", mutate: func(a *UserArgs) { a.CreateHome = ptr(true) }},
				{field: "groups", mutate: func(a *UserArgs) { a.Groups = []string{"media"} }},
				{field: "uid", mutate: func(a *UserArgs) { a.Uid = ptr(995) }},
				{field: "group", mutate: func(a *UserArgs) { a.Group = ptr("media") }},
				{field: "allowGroupRemoval", mutate: func(a *UserArgs) { a.AllowGroupRemoval = ptr(true) }},
			},
		},
		replaceCase[SudoRuleArgs, SudoRuleState]{
			typ: "SudoRule", diff: SudoRule{}.Diff, dbr: true,
			args: func() SudoRuleArgs { return SudoRuleArgs{User: ptr("t3code"), Passwordless: true} },
			state: func(t *testing.T, a SudoRuleArgs) SudoRuleState {
				content, err := sudoersFile(a)
				if err != nil {
					t.Fatal(err)
				}
				return SudoRuleState{File: "t3code", Content: content, Mode: sudoersMode, Owner: "root"}
			},
			rows: []replaceRow[SudoRuleArgs]{
				{field: "user", mutate: func(a *SudoRuleArgs) { a.User = ptr("chris") }},
				{field: "group", mutate: func(a *SudoRuleArgs) { a.User, a.Group = nil, ptr("admins") }},
				{field: "passwordless", mutate: func(a *SudoRuleArgs) { a.Passwordless = false }},
				{field: "commands", mutate: func(a *SudoRuleArgs) { a.Commands = []string{"/usr/bin/apt-get"} }},
				{field: "runAs", mutate: func(a *SudoRuleArgs) { a.RunAs = ptr("www-data") }},
				{field: "file", mutate: func(a *SudoRuleArgs) { a.File = ptr("other") }, replaces: []string{"file"}},
				{field: "directory", mutate: func(a *SudoRuleArgs) { a.Directory = ptr("/etc/sudoers.d.other") }},
			},
		},
		replaceCase[AuthorizedKeyArgs, AuthorizedKeyState]{
			typ: "AuthorizedKey", diff: AuthorizedKey{}.Diff, dbr: true,
			args: func() AuthorizedKeyArgs {
				return AuthorizedKeyArgs{User: "chris", Key: "ssh-ed25519 " + testKeyBody + " chris@laptop"}
			},
			state: stateOf(func(a AuthorizedKeyArgs) AuthorizedKeyState {
				return AuthorizedKeyState{User: a.User, Key: a.Key, Owner: a.User, Mode: authorizedFileMode, DirectoryMode: authorizedDirectoryMode}
			}),
			rows: []replaceRow[AuthorizedKeyArgs]{
				{field: "user", mutate: func(a *AuthorizedKeyArgs) { a.User = "t3code" }, replaces: []string{"key", "user"}},
				{field: "key", mutate: func(a *AuthorizedKeyArgs) { a.Key = "ssh-ed25519 AAAAother1234567890 chris@laptop" }, replaces: []string{"key", "user"}},
				{field: "options", mutate: func(a *AuthorizedKeyArgs) { a.Options = []string{"restrict"} }},
				{field: "path", mutate: func(a *AuthorizedKeyArgs) { a.Path = ptr("/etc/ssh/keys/chris") }},
			},
		},
		replaceCase[SshKeyArgs, SshKeyState]{
			typ: "SshKey", diff: SshKey{}.Diff, dbr: false,
			args: func() SshKeyArgs { return SshKeyArgs{Path: "/home/chris/.ssh/id_ed25519"} },
			state: stateOf(func(a SshKeyArgs) SshKeyState {
				return SshKeyState{Path: a.Path, Type: "ed25519", Owner: "root", Group: "root", PrivateMode: "600", PublicMode: "644"}
			}),
			rows: []replaceRow[SshKeyArgs]{
				{field: "path", mutate: func(a *SshKeyArgs) { a.Path = "/home/chris/.ssh/other" }, replaces: []string{"path", "type"}},
				// a new type deletes the old key first, unlike the TypeScript: kept on purpose (#159)
				{field: "type", mutate: func(a *SshKeyArgs) { a.Type = ptr("rsa") }, replaces: []string{"path", "type"}, dbr: ptr(true)},
				{field: "bits", mutate: func(a *SshKeyArgs) { a.Bits = ptr(4096) }},
				{field: "comment", mutate: func(a *SshKeyArgs) { a.Comment = ptr("chris@pi") }},
				{field: "owner", mutate: func(a *SshKeyArgs) { a.Owner = ptr("chris") }},
				{field: "group", mutate: func(a *SshKeyArgs) { a.Group = ptr("chris") }},
				{field: "allowDelete", mutate: func(a *SshKeyArgs) { a.AllowDelete = ptr(true) }},
			},
		},
		replaceCase[ManagedLineArgs, ManagedLineState]{
			typ: "ManagedLine", diff: ManagedLine{}.Diff, dbr: true,
			args: func() ManagedLineArgs { return ManagedLineArgs{Path: "/etc/environment", Line: "A=1", Marker: "a"} },
			state: func(t *testing.T, a ManagedLineArgs) ManagedLineState {
				s, _, err := resolveLine(a)
				if err != nil {
					t.Fatal(err)
				}
				return s
			},
			rows: []replaceRow[ManagedLineArgs]{
				{field: "path", mutate: func(a *ManagedLineArgs) { a.Path = "/etc/profile" }, replaces: []string{"path", "marker"}},
				{field: "line", mutate: func(a *ManagedLineArgs) { a.Line = "A=2" }},
				{field: "marker", mutate: func(a *ManagedLineArgs) { a.Marker = "b" }, replaces: []string{"path", "marker"}},
				{field: "position", mutate: func(a *ManagedLineArgs) { a.Position = ptr("start") }},
				{field: "anchor", mutate: func(a *ManagedLineArgs) { a.Position, a.Anchor = ptr("after"), ptr("^PATH=") }},
				{field: "comment", mutate: func(a *ManagedLineArgs) { a.Comment = ptr("the A") }},
			},
		},
		replaceCase[KernelCmdlineArgs, KernelCmdlineState]{
			typ: "KernelCmdline", diff: KernelCmdline{}.Diff, dbr: false,
			args: func() KernelCmdlineArgs { return KernelCmdlineArgs{Flags: []string{"rootwait"}} },
			state: stateOf(func(a KernelCmdlineArgs) KernelCmdlineState {
				return KernelCmdlineState{Flags: a.Flags, Path: "/boot/firmware/cmdline.txt", Cmdline: "console=tty1 rootwait"}
			}),
			rows: []replaceRow[KernelCmdlineArgs]{
				{field: "flags", mutate: func(a *KernelCmdlineArgs) { a.Flags = []string{"cgroup_memory=1"} }},
				{field: "path", mutate: func(a *KernelCmdlineArgs) { a.Path = ptr("/boot/cmdline.txt") }},
			},
		},
		replaceCase[SystemdUnitArgs, SystemdUnitState]{
			typ: "SystemdUnit", diff: SystemdUnit{}.Diff, dbr: true,
			args:  func() SystemdUnitArgs { return SystemdUnitArgs{Name: "t3code.service", Unit: "[Service]\n"} },
			state: stateOf(unitWanted),
			rows: []replaceRow[SystemdUnitArgs]{
				{field: "name", mutate: func(a *SystemdUnitArgs) { a.Name = "other.service" }, replaces: []string{"name"}},
				{field: "unit", mutate: func(a *SystemdUnitArgs) { a.Unit = "[Service]\nUser=t3code\n" }},
				{field: "enabled", mutate: func(a *SystemdUnitArgs) { a.Enabled = ptr(false) }},
				{field: "started", mutate: func(a *SystemdUnitArgs) { a.Started = ptr(false) }},
				{field: "mode", mutate: func(a *SystemdUnitArgs) { a.Mode = ptr("0600") }},
				{field: "directory", mutate: func(a *SystemdUnitArgs) { a.Directory = ptr("/run/systemd/system") }},
			},
		},
		replaceCase[SystemdUserUnitArgs, SystemdUserUnitState]{
			typ: "SystemdUserUnit", diff: SystemdUserUnit{}.Diff, dbr: true,
			args: func() SystemdUserUnitArgs {
				return SystemdUserUnitArgs{User: "t3code", Name: "t3code", Unit: "[Service]\n"}
			},
			state: stateOf(userUnitWanted),
			rows: []replaceRow[SystemdUserUnitArgs]{
				{field: "createOnly", mutate: func(a *SystemdUserUnitArgs) { a.CreateOnly = ptr(false) }},
				{field: "user", mutate: func(a *SystemdUserUnitArgs) { a.User = "other" }, replaces: []string{"user"}},
				{field: "name", mutate: func(a *SystemdUserUnitArgs) { a.Name = "other" }, replaces: []string{"name"}},
				{field: "unit", mutate: func(a *SystemdUserUnitArgs) { a.Unit = "[Service]\nNice=5\n" }},
				{field: "enabled", mutate: func(a *SystemdUserUnitArgs) { a.Enabled = ptr(false) }},
				{field: "started", mutate: func(a *SystemdUserUnitArgs) { a.Started = ptr(false) }},
				{field: "mode", mutate: func(a *SystemdUserUnitArgs) { a.Mode = ptr("0600") }},
			},
		},
		replaceCase[SystemdInstanceArgs, SystemdInstanceState]{
			typ: "SystemdInstance", diff: SystemdInstance{}.Diff, dbr: true,
			args:  func() SystemdInstanceArgs { return SystemdInstanceArgs{Template: "garage-offsite", Instance: "hourly"} },
			state: stateOf(instanceWanted),
			rows: []replaceRow[SystemdInstanceArgs]{
				{field: "template", mutate: func(a *SystemdInstanceArgs) { a.Template = "other" }, replaces: []string{"template", "instance"}},
				{field: "instance", mutate: func(a *SystemdInstanceArgs) { a.Instance = "daily" }, replaces: []string{"template", "instance"}},
				{field: "enabled", mutate: func(a *SystemdInstanceArgs) { a.Enabled = ptr(false) }},
				{field: "started", mutate: func(a *SystemdInstanceArgs) { a.Started = ptr(false) }},
				// the suffix is part of the unit's name, so a new one is a different unit
				{field: "suffix", mutate: func(a *SystemdInstanceArgs) { a.Suffix = ptr("timer") }, replaces: []string{"template", "instance"}},
			},
		},
		replaceCase[JournaldArgs, JournaldState]{
			typ: "Journald", diff: Journald{}.Diff, dbr: true,
			args: func() JournaldArgs { return JournaldArgs{Settings: map[string]string{"SystemMaxUse": "1G"}} },
			state: stateOf(func(a JournaldArgs) JournaldState {
				return JournaldState{File: "/etc/systemd/journald.conf.d/50-pulumi.conf", Content: journald.JournaldFile(a.Settings)}
			}),
			rows: []replaceRow[JournaldArgs]{
				{field: "settings", mutate: func(a *JournaldArgs) { a.Settings = map[string]string{"SystemMaxUse": "2G"} }},
				{field: "file", mutate: func(a *JournaldArgs) { a.File = ptr("/etc/systemd/journald.conf.d/60-other.conf") }, replaces: []string{"file"}},
				{field: "directory", mutate: func(a *JournaldArgs) { a.Directory = ptr("/etc/systemd/other.d") }},
				{field: "journal", mutate: func(a *JournaldArgs) { a.Journal = ptr("/var/log/other") }},
			},
		},
		replaceCase[HostnameArgs, HostnameState]{
			typ: "Hostname", diff: Hostname{}.Diff, dbr: false,
			args: func() HostnameArgs { return HostnameArgs{Name: "chrispi"} },
			state: stateOf(func(a HostnameArgs) HostnameState {
				return HostnameState{Name: a.Name, Effective: HostnameEffective{Static: a.Name, NamesHost: true}}
			}),
			rows: []replaceRow[HostnameArgs]{
				{field: "name", mutate: func(a *HostnameArgs) { a.Name = "ryzen" }},
				{field: "domain", mutate: func(a *HostnameArgs) { a.Domain = ptr("lan") }},
				{field: "restartAvahi", mutate: func(a *HostnameArgs) { a.RestartAvahi = ptr(false) }},
				{field: "hosts", mutate: func(a *HostnameArgs) { a.Hosts = ptr("/etc/hosts.other") }},
			},
		},
		replaceCase[FstabEntryArgs, FstabEntryState]{
			typ: "FstabEntry", diff: FstabEntry{}.Diff, dbr: true,
			args: func() FstabEntryArgs {
				return FstabEntryArgs{Source: "UUID=abc", Target: "/mnt/storage", Type: "btrfs"}
			},
			state: stateOf(func(a FstabEntryArgs) FstabEntryState {
				s := fstabWanted(a)
				s.Line = fstabLineOf(s)
				return s
			}),
			rows: []replaceRow[FstabEntryArgs]{
				{field: "source", mutate: func(a *FstabEntryArgs) { a.Source = "UUID=def" }},
				{field: "target", mutate: func(a *FstabEntryArgs) { a.Target = "/mnt/other" }, replaces: []string{"target"}},
				{field: "type", mutate: func(a *FstabEntryArgs) { a.Type = "ext4" }},
				{field: "options", mutate: func(a *FstabEntryArgs) { a.Options = []string{"noatime"} }},
				{field: "dump", mutate: func(a *FstabEntryArgs) { a.Dump = ptr(1) }},
				{field: "pass", mutate: func(a *FstabEntryArgs) { a.Pass = ptr(2) }},
				{field: "mount", mutate: func(a *FstabEntryArgs) { a.Mount = ptr(true) }},
				{field: "file", mutate: func(a *FstabEntryArgs) { a.File = ptr("/etc/fstab.other") }},
			},
		},
		replaceCase[SwapArgs, SwapState]{
			typ: "Swap", diff: Swap{}.Diff, dbr: false,
			args: func() SwapArgs { return SwapArgs{Enabled: true, SizeMb: ptr(1024)} },
			state: stateOf(func(a SwapArgs) SwapState {
				return SwapState{Enabled: true, SizeMb: a.SizeMb, Path: swapDefaultPath, OtherSwap: "forbid",
					Active: []SwapActive{{Path: swapDefaultPath}}}
			}),
			rows: []replaceRow[SwapArgs]{
				{field: "enabled", mutate: func(a *SwapArgs) { a.Enabled = false }},
				{field: "sizeMb", mutate: func(a *SwapArgs) { a.SizeMb = ptr(2048) }},
				{field: "path", mutate: func(a *SwapArgs) { a.Path = ptr("/swapfile") }, replaces: []string{"path"}},
				{field: "unit", mutate: func(a *SwapArgs) { a.Unit = ptr("other.swap") }},
				{field: "fstab", mutate: func(a *SwapArgs) { a.Fstab = ptr("/etc/fstab.other") }},
				{field: "otherSwap", mutate: func(a *SwapArgs) { a.OtherSwap = ptr("allow") }},
			},
		},
		// SwapPartition is new in the Go provider: no TypeScript to compare with, so these rows
		// are its own rules (a partition is never moved in place: deletePartition allows the
		// replacement), and they hold it to them.
		replaceCase[SwapPartitionArgs, SwapPartitionState]{
			typ: "SwapPartition", diff: SwapPartition{}.Diff, dbr: true,
			args: func() SwapPartitionArgs {
				return SwapPartitionArgs{Disk: "/dev/nvme0n1", Name: "swap-nvme0", SizeGib: 32, Start: ptr(2048), Priority: 10, DeletePartition: ptr(true)}
			},
			state: stateOf(func(a SwapPartitionArgs) SwapPartitionState {
				s := swapPartDeclared(a)
				s.Device, s.SizeBytes, s.StartSector = "/dev/nvme0n1p3", a.SizeGib<<30, *a.Start
				s.Signature, s.Active = "swap", true
				return s
			}),
			rows: []replaceRow[SwapPartitionArgs]{
				{field: "disk", mutate: func(a *SwapPartitionArgs) { a.Disk = "/dev/nvme1n1" }, replaces: []string{"disk"}},
				{field: "name", mutate: func(a *SwapPartitionArgs) { a.Name = "swap-other" }, replaces: []string{"name"}},
				{field: "sizeGib", mutate: func(a *SwapPartitionArgs) { a.SizeGib = 16 }, replaces: []string{"sizeGib"}},
				{field: "start", mutate: func(a *SwapPartitionArgs) { a.Start = ptr(4096) }, replaces: []string{"start"}},
				{field: "priority", mutate: func(a *SwapPartitionArgs) { a.Priority = 5 }},
				{field: "discard", mutate: func(a *SwapPartitionArgs) { a.Discard = ptr("once") }},
				{field: "persistent", mutate: func(a *SwapPartitionArgs) { a.Persistent = ptr(false) }},
				{field: "deletePartition", mutate: func(a *SwapPartitionArgs) { a.DeletePartition = ptr(false) }},
			},
		},
		replaceCase[SshdConfigArgs, SshdConfigState]{
			typ: "SshdConfig", diff: SshdConfig{}.Diff, dbr: true,
			args: func() SshdConfigArgs {
				return SshdConfigArgs{Settings: &SshdSettings{PasswordAuthentication: ptr(false)}}
			},
			state: stateOf(func(a SshdConfigArgs) SshdConfigState {
				_, settings, _, match := sshdRendered(a)
				return SshdConfigState{File: "/etc/ssh/sshd_config.d/50-pulumi.conf", Rendered: settings, Match: match}
			}),
			rows: []replaceRow[SshdConfigArgs]{
				{field: "file", mutate: func(a *SshdConfigArgs) { a.File = ptr("/etc/ssh/sshd_config.d/60-other.conf") }, replaces: []string{"file"}},
				{field: "settings", mutate: func(a *SshdConfigArgs) { a.Settings.PasswordAuthentication = ptr(true) }},
				{field: "unchecked", mutate: func(a *SshdConfigArgs) { a.Unchecked = map[string]string{"MaxAuthTries": "6"} }},
				{field: "match", mutate: func(a *SshdConfigArgs) { a.Match = &SshdMatch{User: ptr("chris")} }},
				{field: "directory", mutate: func(a *SshdConfigArgs) { a.Directory = ptr("/etc/ssh/other.d") }},
				{field: "config", mutate: func(a *SshdConfigArgs) { a.Config = ptr("/etc/ssh/other_config") }},
			},
		},
		replaceCase[BootConfigArgs, BootConfigState]{
			typ: "BootConfig", diff: BootConfig{}.Diff, dbr: true,
			args: func() BootConfigArgs { return BootConfigArgs{Settings: &BootSettings{ArmBoost: ptr(true)}} },
			state: stateOf(func(a BootConfigArgs) BootConfigState {
				_, settings := bootRendered(a)
				return BootConfigState{Section: bootconfig.DefaultSection, Settings: settings}
			}),
			rows: []replaceRow[BootConfigArgs]{
				{field: "section", mutate: func(a *BootConfigArgs) { a.Section = ptr("pi5") }, replaces: []string{"section"}},
				{field: "settings", mutate: func(a *BootConfigArgs) { a.Settings.ArmBoost = ptr(false) }},
				{field: "unchecked", mutate: func(a *BootConfigArgs) { a.Unchecked = map[string]string{"gpu_mem": "16"} }},
				{field: "overlays", mutate: func(a *BootConfigArgs) { a.Overlays = []string{"disable-bt"} }},
				{field: "path", mutate: func(a *BootConfigArgs) { a.Path = ptr("/boot/config.txt") }},
			},
		},
		replaceCase[ManagedFileArgs, ManagedFileState]{
			typ: "ManagedFile", diff: ManagedFile{}.Diff, dbr: false,
			args: func() ManagedFileArgs { return ManagedFileArgs{Path: "/etc/motd", Content: "hello\n"} },
			state: stateOf(func(a ManagedFileArgs) ManagedFileState {
				w := wantedOf(a)
				return ManagedFileState{Path: w.path, Mode: w.mode, Owner: w.owner, Group: w.group,
					ReloadSystemd: ptr(w.reloadSystemd), Digest: digestOf([]byte(w.content))}
			}),
			rows: []replaceRow[ManagedFileArgs]{
				{field: "createOnly", mutate: func(a *ManagedFileArgs) { a.CreateOnly = ptr(false) }},
				{field: "path", mutate: func(a *ManagedFileArgs) { a.Path = "/etc/issue" }, replaces: []string{"path"}},
				{field: "content", mutate: func(a *ManagedFileArgs) { a.Content = "bye\n" }},
				{field: "mode", mutate: func(a *ManagedFileArgs) { a.Mode = ptr("0600") }},
				{field: "owner", mutate: func(a *ManagedFileArgs) { a.Owner = ptr("chris") }},
				{field: "group", mutate: func(a *ManagedFileArgs) { a.Group = ptr("chris") }},
				{field: "reloadSystemd", mutate: func(a *ManagedFileArgs) { a.ReloadSystemd = ptr(true) }},
			},
		},
		replaceCase[ProtectedFileArgs, ProtectedFileState]{
			typ: "ProtectedFile", diff: ProtectedFile{}.Diff, dbr: true,
			// enforce once: the diff never asks the source, so no command runs here
			args: func() ProtectedFileArgs {
				return ProtectedFileArgs{Path: "/etc/secret", Source: Source{Kind: "file", Path: ptr("/nonexistent")}, Enforce: ptr("once")}
			},
			state: stateOf(func(a ProtectedFileArgs) ProtectedFileState {
				s := wantedProtectedOf(a)
				s.Digest = "x"
				return s
			}),
			rows: []replaceRow[ProtectedFileArgs]{
				{field: "path", mutate: func(a *ProtectedFileArgs) { a.Path = "/etc/other" }, replaces: []string{"path"}},
				{field: "source", mutate: func(a *ProtectedFileArgs) { a.Source.Path = ptr("/nonexistent/other") }},
				{field: "mode", mutate: func(a *ProtectedFileArgs) { a.Mode = ptr("0640") }},
				{field: "owner", mutate: func(a *ProtectedFileArgs) { a.Owner = ptr("chris") }},
				{field: "group", mutate: func(a *ProtectedFileArgs) { a.Group = ptr("chris") }},
				{field: "enforce", mutate: func(a *ProtectedFileArgs) { a.Enforce = ptr("never") }},
			},
		},
	}
}

func TestReplaceRules(t *testing.T) {
	for _, c := range replaceCases() {
		t.Run(c.name(), c.run)
	}
}

// Every resource type the provider registers has rules above.
func TestReplaceRulesCoverEveryResource(t *testing.T) {
	server, err := integration.NewServer(t.Context(), Name, semver.MustParse("0.0.1"), integration.WithProvider(Provider()))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.GetSchema(p.GetSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Resources map[string]json.RawMessage `json:"resources"`
	}
	if err := json.Unmarshal([]byte(resp.Schema), &schema); err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, c := range replaceCases() {
		covered[c.name()] = true
	}
	for token := range schema.Resources {
		typ := token[strings.LastIndex(token, ":")+1:]
		if !covered[typ] {
			t.Errorf("no replace rules for %s", token)
		}
	}
	if len(schema.Resources) != len(covered) {
		t.Errorf("%d resources registered, %d with rules", len(schema.Resources), len(covered))
	}
}

// replaceKeys are the properties a diff replaces on, of any of the three replace kinds.
func replaceKeys(d p.DiffResponse) []string {
	var out []string
	for k, v := range d.DetailedDiff {
		if v.Kind == p.UpdateReplace || v.Kind == p.AddReplace || v.Kind == p.DeleteReplace {
			out = append(out, k)
		}
	}
	return out
}
