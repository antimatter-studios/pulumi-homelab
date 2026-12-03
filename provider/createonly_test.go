package homelab

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/antimatter-studios/pulumi-homelab/provider/remote/remotetest"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

func checkCreateOnly(t *testing.T, typ string, inputs property.Map) property.Map {
	t.Helper()
	s := newServer(t, nil)
	checked, err := s.Check(p.CheckRequest{Urn: urnOf(typ, "seed"), Inputs: inputs.Set("createOnly", property.New(true))})
	if err != nil || len(checked.Failures) != 0 {
		t.Fatalf("check: %v, %v", checked.Failures, err)
	}
	if got, ok := checked.Inputs.GetOk("createOnly"); !ok || !got.IsBool() || !got.AsBool() {
		t.Fatal("Check discarded createOnly")
	}
	return checked.Inputs
}

func TestCreateOnlyCheck(t *testing.T) {
	for _, tc := range []struct {
		typ string
		in  property.Map
	}{
		{"Directory", props(map[string]property.Value{"path": property.New("/home/example")})},
		{"ManagedFile", fileInputs("/home/example/.profile", "seed")},
		{"Symlink", props(map[string]property.Value{"path": property.New("/home/example/tool"), "target": property.New("/bin/tool")})},
		{"User", props(map[string]property.Value{"name": property.New("example"), "shell": property.New("/bin/bash")})},
		{"Archive", props(map[string]property.Value{
			"name": property.New("tool"), "prefix": property.New("/home/example/tool"),
			"url": property.New("https://example.com/tool.tar.gz"), "sha256": property.New(strings.Repeat("0", 64)),
		})},
		{"OfficialInstall", props(map[string]property.Value{
			"account": property.New("example"), "home": property.New("/home/example"),
			"bin": property.New("/home/example/bin/tool"), "installer": property.New("true"),
		})},
		{"SystemdUserUnit", props(map[string]property.Value{
			"user": property.New("example"), "name": property.New("tool"), "unit": property.New("[Service]\nExecStart=/bin/true\n"),
		})},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			checked := checkCreateOnly(t, tc.typ, tc.in)
			for _, key := range seedSecretFields["homelab:index:"+tc.typ] {
				if input, ok := checked.GetOk(key); ok && !input.IsSecret() {
					t.Errorf("checked %s can appear in the preview", key)
				}
			}
		})
	}
}

func createOnlyFileTestServer(t *testing.T) (*remotetest.Runner, property.Map, string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("create-only publication uses Linux filesystem operations")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	path := filepath.Join(temp, "seed")
	inputs := fileInputs(path, "declared-secret").Set("createOnly", property.New(true))
	return shellStepRunner(t, map[string]string{
		"python3": "", "cat": "", "chmod": "", "chown": "", "mkdir": "", "mktemp": "",
		"stat": "", "sha256sum": "", "mv": "", "rm": "",
	}), inputs, path
}

func TestCreateOnlyFileLifecycle(t *testing.T) {
	runner, inputs, path := createOnlyFileTestServer(t)
	if err := os.WriteFile(path, []byte("personal-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1_500_000_000, 0)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s := configured(t, runner)
	created, err := s.Create(p.CreateRequest{Urn: fileURN, Properties: inputs})
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := s.Read(p.ReadRequest{Urn: fileURN, ID: path, Inputs: inputs, Properties: created.Properties})
	if err != nil || refreshed.ID != path {
		t.Fatalf("refresh: %q, %v", refreshed.ID, err)
	}
	imported, err := s.Read(p.ReadRequest{Urn: fileURN, ID: "create-only:" + path})
	if err != nil || imported.ID != path {
		t.Fatalf("import: %q, %v", imported.ID, err)
	}
	if got := imported.Inputs.Get("createOnly"); !got.IsBool() || !got.AsBool() {
		t.Fatal("import lost policy")
	}
	if got := imported.Inputs.Get("content"); got.IsString() && got.AsString() != "" {
		t.Fatal("import exposed existing content")
	}
	newInputs := inputs.Set("content", property.New("replacement-secret")).Set("mode", property.New("0666"))
	updated, err := s.Update(p.UpdateRequest{Urn: fileURN, ID: path, State: refreshed.Properties, Inputs: newInputs})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(p.DeleteRequest{Urn: fileURN, ID: path, Properties: updated.Properties}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() ||
		before.ModTime() != after.ModTime() || !reflect.DeepEqual(before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)) {
		t.Fatalf("existing file metadata changed: %v, %v, %v", before, after, err)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "personal-secret\n" {
		t.Fatal("existing bytes changed")
	}
}

func TestReadOnlyHomeTunnelRoundTrip(t *testing.T) {
	s := newServer(t, nil)
	urn := urnOf("SshTunnel", "seed")
	inputs := props(map[string]property.Value{
		"to": property.New("example@example.net"), "runAs": property.New("example"), "identity": property.New("/home/example/.ssh/id"),
		"forwards":     property.New([]property.Value{property.New(map[string]property.Value{"remote": property.New(2222.0), "local": property.New(22.0)})}),
		"readOnlyHome": property.New(true),
	})
	checked, err := s.Check(p.CheckRequest{Urn: urn, Inputs: inputs})
	if err != nil || len(checked.Failures) != 0 {
		t.Fatalf("check: %v, %v", checked.Failures, err)
	}
	if got, ok := checked.Inputs.GetOk("readOnlyHome"); !ok || !got.IsBool() || !got.AsBool() {
		t.Fatal("Check discarded readOnlyHome")
	}
	resolved, err := resolveTunnel(SshTunnelArgs{To: "example@example.net", RunAs: "example",
		Identity: "/home/example/.ssh/id", Forwards: []TunnelForward{{Remote: 2222, Local: 22}}, ReadOnlyHome: onlyFlag()})
	if err != nil {
		t.Fatal(err)
	}
	file := tunnelUnit(resolved)
	for _, setting := range []string{"\nProtectHome=read-only\n", "-o StrictHostKeyChecking=yes", "-o UpdateHostKeys=no"} {
		if !strings.Contains(file, setting) {
			t.Errorf("rendered tunnel is missing %q", setting)
		}
	}
	runner := remotetest.New().On(asRoot(readTunnelCommand(resolved.Unit, resolved.Directory)), remotetest.Reply{
		Stdout: file + tunnelFileMarker + "\nActiveState=active\nNRestarts=0\nMainPID=1\n" + tunnelCmdMarker + "\n-R\n2222:localhost:22\n",
	})
	api := configured(t, runner)
	imported, err := api.Read(p.ReadRequest{ID: resolved.Unit, Urn: urn})
	if err != nil {
		t.Fatal(err)
	}
	for _, values := range []property.Map{imported.Inputs, imported.Properties} {
		if !values.Get("readOnlyHome").AsBool() {
			t.Fatal("import lost readOnlyHome")
		}
	}
	refreshed, err := api.Read(p.ReadRequest{ID: resolved.Unit, Urn: urn, Inputs: checked.Inputs, Properties: imported.Properties})
	if err != nil || !refreshed.Properties.Get("readOnlyHome").AsBool() {
		t.Fatalf("refresh lost readOnlyHome: %v", err)
	}
}

func TestCreateOnlyPreviewDiagnosticsAndTransition(t *testing.T) {
	const target = "/home/person/example"
	var diagnostics bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&diagnostics, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	runner := remotetest.New().WhenInput(contains2("python3 -I -c"), func(_, payload string) remotetest.Reply {
		var req seedRequest
		if err := json.Unmarshal([]byte(payload), &req); err != nil || req.Publish || len(req.Body) != 0 {
			t.Fatal("preview transmitted or attempted to write file bytes")
		}
		return remotetest.Reply{Stdout: `{"kind":"file","mode":"0600","owner":"www-data","group":"www-data","digest":"observed-secret"}`}
	}, 0)
	s := configured(t, runner)
	inputs := fileInputs(target, "declared-secret").Set("createOnly", property.New(true))
	if _, err := s.Create(p.CreateRequest{Urn: fileURN, Properties: inputs, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	got := diagnostics.String()
	for _, part := range []string{target, "mode", "content", "retaining"} {
		if !strings.Contains(got, part) {
			t.Errorf("preview did not report %q: %s", part, got)
		}
	}
	if strings.Contains(got, "secret") {
		t.Fatal("preview reported file data")
	}

	legacy := props(map[string]property.Value{
		"path": property.New(target), "digest": property.New("old-digest"), "mode": property.New("0600"),
		"owner": property.New("www-data"), "group": property.New("www-data"),
	})
	diff, err := s.Diff(p.DiffRequest{Urn: fileURN, ID: target, State: legacy, Inputs: inputs})
	if err != nil || !diff.HasChanges || diff.DetailedDiff["createOnly"].Kind != p.Update {
		t.Fatalf("enabling must be an in-place update: %+v %v", diff, err)
	}
	_, err = s.Diff(p.DiffRequest{Urn: fileURN, ID: target, State: legacy, Inputs: inputs.Set("path", property.New(target+"-elsewhere"))})
	requireStepError(t, err, "enable createOnly before changing")
}

func TestCreateOnlyUserRefusesMismatchedIdentity(t *testing.T) {
	const name = "person"
	runner := remotetest.New().
		On("getent passwd -- 'person'", remotetest.Reply{Stdout: "person:x:1234:1234::/home/other:/bin/bash\n"}).
		On("id -nG -- 'person' && id -gn -- 'person'", remotetest.Reply{Stdout: "person\nperson\n"})
	s := configured(t, runner)
	urn := urnOf("User", name)
	inputs := props(map[string]property.Value{
		"createOnly": property.New(true), "name": property.New(name), "uid": property.New(1234.0),
		"home": property.New("/home/person"), "shell": property.New("/bin/bash"), "createHome": property.New(false),
	})
	for _, preview := range []bool{false, true} {
		_, err := s.Create(p.CreateRequest{Urn: urn, Properties: inputs, DryRun: preview})
		requireStepError(t, err, "home path does not match")
	}
	_, err := s.Create(p.CreateRequest{Urn: urn, Properties: inputs.Set("uid", property.New(5678.0))})
	requireStepError(t, err, "uid does not match")
	state := inputs.Set("groups", property.New([]property.Value{})).Set("allowGroupRemoval", property.New(false))
	_, err = s.Read(p.ReadRequest{ID: name, Urn: urn, Properties: state})
	requireStepError(t, err, "home path does not match")
	if got := runner.Commands(); len(got) != 8 {
		t.Fatal("identity verification attempted more than account lookups")
	}
}
