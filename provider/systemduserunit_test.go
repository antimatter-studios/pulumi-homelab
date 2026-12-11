package homelab

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antimatter-studios/pulumi-homelab/provider/remote/remotetest"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

func TestParseUserUnitRead(t *testing.T) {
	const unit = "[Service]\nExecStart=/bin/true\n"
	got, err := parseUserUnitRead("linger\n/home/a/.config/systemd/user/x.service\nUnitFileState=enabled ActiveState=active \n644\n#pulumi-homelab#\n" + unit)
	if err != nil || !got.Linger || !got.Enabled || !got.Started || got.Mode != "0644" || got.Unit != unit || got.Path != "/home/a/.config/systemd/user/x.service" {
		t.Errorf("%+v %v", got, err)
	}
	// The account's systemd is not up: nothing is known to be enabled or running.
	got, err = parseUserUnitRead("none\n/p\n\n644\n#pulumi-homelab#\n" + unit)
	if err != nil || got.Linger || got.Enabled || got.Started || got.Unit != unit {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := parseUserUnitRead("none\n"); err == nil {
		t.Error("a short answer is refused")
	}
}

func TestUserUnitApplyCommand(t *testing.T) {
	running := userUnitWanted(SystemdUserUnitArgs{User: "jon", Name: "t3", Unit: "[Service]\n"})
	if command, data := userUnitApplyCommand(running, &running); command != "" || data != nil {
		t.Errorf("nothing to do sends nothing: %q %q", command, data)
	}
	noLinger := running
	noLinger.Linger = false
	command, data := userUnitApplyCommand(running, &noLinger)
	if !strings.Contains(command, "loginctl enable-linger 'jon'") || strings.Contains(command, "restart") || data != nil {
		t.Errorf("only lingering: %q %q", command, data)
	}
	stopped := running
	stopped.Started = false
	if command, data = userUnitApplyCommand(running, &stopped); !strings.Contains(command, "systemctl --user restart") || strings.Contains(command, "daemon-reload") || data != nil {
		t.Errorf("only starting: %q %q", command, data)
	}
	if command, data = userUnitApplyCommand(running, nil); !strings.Contains(command, "systemctl --user enable") || string(data) != "[Service]\n" {
		t.Errorf("a new unit: %q %q", command, data)
	}
}

func TestSystemdUserUnitLifecycle(t *testing.T) {
	const id = "person/tool"
	const unit = "[Service]\nExecStart=/bin/true"
	const path = "/home/person/.config/systemd/user/tool.service"
	urn := urnOf("SystemdUserUnit", "tool")
	inputs := props(map[string]property.Value{
		"user": property.New("person"), "name": property.New("tool"), "unit": property.New(unit),
	})

	for _, tc := range []struct {
		name         string
		observed     string
		imported     bool
		wantChanges  bool
		wantRetained bool
	}{
		{name: "unchanged", observed: unit + "\n"},
		{name: "edited", observed: unit + "\nNice=5\n", wantChanges: true, wantRetained: true},
		{name: "newline removed", observed: unit, wantRetained: true},
		{name: "imported without newline", observed: unit, imported: true, wantRetained: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := ""
			fake := remotetest.New().
				When(contains2("systemctl --user show"), func(string) remotetest.Reply {
					if content == "" {
						return remotetest.Reply{Code: 8}
					}
					return remotetest.Reply{Stdout: "linger\n" + path + "\nUnitFileState=enabled ActiveState=active\n644\n#pulumi-homelab#\n" + content}
				}, 0).
				WhenInput(contains2("loginctl enable-linger"), func(_ string, data string) remotetest.Reply {
					if data != unit+"\n" {
						t.Errorf("wrote %q, want %q", data, unit+"\n")
					}
					content = data
					return remotetest.Reply{}
				}, 1).
				When(contains2("sha256sum"), func(command string) remotetest.Reply {
					if !strings.Contains(command, digestOf([]byte(content))) {
						return remotetest.Reply{Code: 11}
					}
					content = ""
					return remotetest.Reply{}
				}, 1)
			s := configured(t, fake)
			readRequest := p.ReadRequest{ID: id, Urn: urn}
			if !tc.imported {
				created, err := s.Create(p.CreateRequest{Urn: urn, Properties: inputs})
				if err != nil {
					t.Fatal(err)
				}
				readRequest.Properties = created.Properties
				readRequest.Inputs = inputs
			}
			content = tc.observed
			read, err := s.Read(readRequest)
			if err != nil {
				t.Fatal(err)
			}
			t.Run("diff", func(t *testing.T) {
				diff, err := s.Diff(p.DiffRequest{ID: id, Urn: urn, State: read.Properties, Inputs: inputs})
				if err != nil || diff.HasChanges != tc.wantChanges {
					t.Fatalf("diff after read: %+v, %v; want changes %t", diff, err, tc.wantChanges)
				}
			})
			if err := s.Delete(p.DeleteRequest{ID: id, Urn: urn, Properties: read.Properties}); err != nil {
				t.Fatal(err)
			}
			if (content != "") != tc.wantRetained {
				t.Fatalf("content after delete = %q; want retained %t", content, tc.wantRetained)
			}
		})
	}
}

// The write runs in a real shell with the account switch and systemd stood in for.
func TestUserUnitApplyWritesAsTheAccount(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(bin, "log")
	stub("getent", "echo 'jon:x:1:1::"+home+":/bin/sh'")
	stub("id", "echo 1")
	stub("loginctl", "echo loginctl \"$@\" >> "+log)
	stub("systemctl", "echo systemctl \"$@\" >> "+log)
	// runuser -u jon -- env -i A=.. PATH=.. sh -c CMD: keep the stubs on PATH.
	stub("runuser", `shift 3; h=; for a in "$@"; do case "$a" in HOME=*) h=${a#HOME=};; esac; last=$a; done; HOME=$h sh -c "$last"`)
	// mv -T is GNU; this stands in for it where the test runs on a Mac.
	stub("mv", `shift 2; exec /bin/mv -- "$@"`)
	command, data := userUnitApplyCommand(userUnitWanted(SystemdUserUnitArgs{User: "jon", Name: "t3", Unit: "[Service]\nExecStart=/bin/true"}), nil)
	run := exec.Command("sh", "-c", command)
	run.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
	run.Stdin = strings.NewReader(string(data))
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	written, err := os.ReadFile(filepath.Join(home, ".config/systemd/user/t3.service"))
	if err != nil || string(written) != "[Service]\nExecStart=/bin/true\n" {
		t.Errorf("%q %v", written, err)
	}
	left, _ := os.ReadDir(filepath.Join(home, ".config/systemd/user"))
	if len(left) != 1 {
		t.Errorf("a staging file was left: %v", left)
	}
	calls, _ := os.ReadFile(log)
	want := "loginctl enable-linger jon\nsystemctl start user@1.service\nsystemctl --user daemon-reload\nsystemctl --user enable t3.service\nsystemctl --user restart t3.service\n"
	if string(calls) != want {
		t.Errorf("got %s want %s", calls, want)
	}
}

// createOnlyUserUnitState is a create-only unit as state keeps it, settled and lingering.
func createOnlyUserUnitState(unit, digest string) property.Map {
	return props(map[string]property.Value{
		"createOnly": property.New(true), "user": property.New("person"), "name": property.New("tool"),
		"unit": property.New(unit), "enabled": property.New(true), "started": property.New(true),
		"mode": property.New("0644"), "path": property.New("/home/person/.config/systemd/user/tool.service"),
		"linger": property.New(true), "unitFileState": property.New("enabled"), "writtenDigest": property.New(digest),
	})
}

func userUnitInputs(unit, name string, createOnly bool) property.Map {
	return props(map[string]property.Value{
		"createOnly": property.New(createOnly), "user": property.New("person"), "name": property.New(name), "unit": property.New(unit),
	})
}

func TestSystemdUserUnitDropsCreateOnlyInPlace(t *testing.T) {
	const id = "person/tool"
	const unit = "[Service]\nExecStart=/bin/true\n"
	const path = "/home/person/.config/systemd/user/tool.service"
	urn := urnOf("SystemdUserUnit", "tool")
	digest := digestOf([]byte(unit))
	fake := remotetest.New()
	s := configured(t, fake)
	before := len(fake.Commands())
	state := createOnlyUserUnitState(unit, digest)
	inputs := userUnitInputs(unit, "tool", false)

	diff, err := s.Diff(p.DiffRequest{ID: id, Urn: urn, State: state, Inputs: inputs})
	if err != nil || !diff.HasChanges || diff.DetailedDiff["createOnly"].Kind != p.Update || len(diff.DetailedDiff) != 1 {
		t.Fatalf("dropping createOnly alone must be an in-place update: %+v %v", diff, err)
	}
	if _, err := s.Update(p.UpdateRequest{ID: id, Urn: urn, State: state, Inputs: inputs, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	updated, err := s.Update(p.UpdateRequest{ID: id, Urn: urn, State: state, Inputs: inputs})
	if err != nil {
		t.Fatal(err)
	}
	out := updated.Properties
	if out.Get("createOnly").AsBool() || out.Get("path").AsString() != path || out.Get("writtenDigest").AsString() != digest {
		t.Errorf("policy-only transition output %v", out)
	}
	if ran := fake.Commands()[before:]; len(ran) != 0 {
		t.Errorf("a policy-only transition ran commands: %q", ran)
	}

	// Managed now: another name replaces, and the old unit is removed because its digest matches.
	managed := createOnlyUserUnitState(unit, digest).Set("createOnly", property.New(false))
	diff, err = s.Diff(p.DiffRequest{ID: id, Urn: urn, State: managed, Inputs: userUnitInputs(unit, "renamed", false)})
	if err != nil || diff.DetailedDiff["name"].Kind != p.UpdateReplace || !diff.DeleteBeforeReplace {
		t.Fatalf("a managed rename must replace: %+v %v", diff, err)
	}
	removed := false
	fake.When(contains2("sha256sum"), func(command string) remotetest.Reply {
		removed = strings.Contains(command, digest) && strings.Contains(command, "disable --now") && strings.Contains(command, "tool.service")
		return remotetest.Reply{}
	}, 1)
	if err := s.Delete(p.DeleteRequest{ID: id, Urn: urn, Properties: managed}); err != nil || !removed {
		t.Fatalf("the old managed unit was not removed: %v %q", err, fake.Commands())
	}
}

func TestSystemdUserUnitDropsCreateOnlyWithContentChange(t *testing.T) {
	const id = "person/tool"
	const unit = "[Service]\nExecStart=/bin/true\n"
	const edited = "[Service]\nExecStart=/bin/false\n"
	const path = "/home/person/.config/systemd/user/tool.service"
	urn := urnOf("SystemdUserUnit", "tool")
	content := unit
	fake := remotetest.New().
		When(contains2("systemctl --user show"), func(string) remotetest.Reply {
			return remotetest.Reply{Stdout: "linger\n" + path + "\nUnitFileState=enabled ActiveState=active\n644\n#pulumi-homelab#\n" + content}
		}, 0).
		WhenInput(contains2("mv -T"), func(_ string, data string) remotetest.Reply {
			content = data
			return remotetest.Reply{}
		}, 1)
	s := configured(t, fake)
	state := createOnlyUserUnitState(unit, digestOf([]byte(unit)))
	inputs := userUnitInputs(edited, "tool", false)

	diff, err := s.Diff(p.DiffRequest{ID: id, Urn: urn, State: state, Inputs: inputs})
	if err != nil || !diff.HasChanges || diff.DetailedDiff["createOnly"].Kind != p.Update {
		t.Fatalf("dropping createOnly with an edit must update in place: %+v %v", diff, err)
	}
	for _, kind := range diff.DetailedDiff {
		if kind.Kind == p.UpdateReplace {
			t.Fatalf("no replacement expected: %+v", diff)
		}
	}
	updated, err := s.Update(p.UpdateRequest{ID: id, Urn: urn, State: state, Inputs: inputs})
	if err != nil {
		t.Fatal(err)
	}
	out := updated.Properties
	if content != edited || out.Get("createOnly").AsBool() || out.Get("unit").AsString() != edited ||
		out.Get("path").AsString() != path || out.Get("writtenDigest").AsString() != digestOf([]byte(edited)) {
		t.Errorf("content %q, output %v", content, out)
	}
	if !fake.Ran("systemctl --user restart") {
		t.Errorf("the edited unit was not restarted: %q", fake.Commands())
	}
}

func TestSystemdUserUnitCreateOnlyStillGuarded(t *testing.T) {
	const id = "person/tool"
	const unit = "[Service]\nExecStart=/bin/true\n"
	urn := urnOf("SystemdUserUnit", "tool")
	fake := remotetest.New().On("getent passwd -- 'person'", remotetest.Reply{Code: 2})
	s := configured(t, fake)
	managed := createOnlyUserUnitState(unit, digestOf([]byte(unit))).Set("createOnly", property.New(false))
	// Turning createOnly on together with a new identity is still refused.
	_, err := s.Diff(p.DiffRequest{ID: id, Urn: urn, State: managed, Inputs: userUnitInputs(unit, "renamed", true)})
	requireStepError(t, err, "enable createOnly before changing")
	// Keeping createOnly keeps the create-only path, which looks the account up and reports no policy change.
	diff, err := s.Diff(p.DiffRequest{ID: id, Urn: urn, State: createOnlyUserUnitState(unit, ""), Inputs: userUnitInputs(unit, "tool", true)})
	if _, policy := diff.DetailedDiff["createOnly"]; err != nil || policy {
		t.Fatalf("create-only unit kept: %+v %v", diff, err)
	}
	if !fake.Ran("getent passwd") {
		t.Error("the create-only diff did not run")
	}
}

// A create-only unit has no digest in state. Dropping createOnly adopts the digest of the unit when
// the file still holds it, so a later managed rename removes the old file; when the file was edited
// outside Pulumi, no digest is invented and deletion still leaves it in place.
func TestSystemdUserUnitDropsCreateOnlyAdoptsDigest(t *testing.T) {
	const id = "person/tool"
	const unit = "[Service]\nExecStart=/bin/true\n"
	const path = "/home/person/.config/systemd/user/tool.service"
	urn := urnOf("SystemdUserUnit", "tool")
	digest := digestOf([]byte(unit))

	for _, tc := range []struct {
		name     string
		onDisk   string
		adopted  bool
		retained bool
	}{
		{name: "unchanged", onDisk: unit, adopted: true},
		{name: "edited outside Pulumi", onDisk: unit + "Nice=5\n", retained: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := tc.onDisk
			fake := remotetest.New().
				When(contains2("systemctl --user show"), func(string) remotetest.Reply {
					return remotetest.Reply{Stdout: "linger\n" + path + "\nUnitFileState=enabled ActiveState=active\n644\n#pulumi-homelab#\n" + content}
				}, 0).
				When(contains2("sha256sum"), func(command string) remotetest.Reply {
					if !strings.Contains(command, digestOf([]byte(content))) {
						return remotetest.Reply{Code: 11}
					}
					content = ""
					return remotetest.Reply{}
				}, 1)
			s := configured(t, fake)
			before := len(fake.Commands())
			state := createOnlyUserUnitState(unit, "").Delete("writtenDigest")
			inputs := userUnitInputs(unit, "tool", false)

			preview, err := s.Update(p.UpdateRequest{ID: id, Urn: urn, State: state, Inputs: inputs, DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := preview.Properties.GetOk("writtenDigest"); ok || len(fake.Commands()) != before {
				t.Errorf("the preview adopted a digest or ran commands: %v %q", preview.Properties, fake.Commands()[before:])
			}
			updated, err := s.Update(p.UpdateRequest{ID: id, Urn: urn, State: state, Inputs: inputs})
			if err != nil {
				t.Fatal(err)
			}
			out := updated.Properties
			got, hasDigest := out.GetOk("writtenDigest")
			if out.Get("createOnly").AsBool() || hasDigest != tc.adopted || (tc.adopted && got.AsString() != digest) {
				t.Errorf("transition output %v; want digest adopted %t", out, tc.adopted)
			}
			for _, command := range fake.Commands()[before:] {
				if !strings.Contains(command, "systemctl --user show") {
					t.Errorf("the transition did more than read the unit: %q", command)
				}
			}

			diff, err := s.Diff(p.DiffRequest{ID: id, Urn: urn, State: out, Inputs: userUnitInputs(unit, "renamed", false)})
			if err != nil || diff.DetailedDiff["name"].Kind != p.UpdateReplace || !diff.DeleteBeforeReplace {
				t.Fatalf("a managed rename must replace: %+v %v", diff, err)
			}
			if err := s.Delete(p.DeleteRequest{ID: id, Urn: urn, Properties: out}); err != nil {
				t.Fatal(err)
			}
			if (content != "") != tc.retained {
				t.Errorf("content after delete %q; want retained %t (commands %q)", content, tc.retained, fake.Commands())
			}
			if !tc.adopted && fake.Ran("sha256sum") {
				t.Errorf("a unit without a digest was not simply left in place: %q", fake.Commands())
			}
		})
	}
}
