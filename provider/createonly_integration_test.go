//go:build integration

package homelab

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

// This fixture runs the provider directly as root, matching escalation=none.
// The general shell fixture runs as chris, who does not exist in this image.
type createOnlyRootRunner struct{ dockerRunner }

func (d createOnlyRootRunner) Run(ctx context.Context, command string, stdin []byte) ([]byte, []byte, int, error) {
	return d.runAs(ctx, "0", command, stdin)
}

func createOnlySystemd(t *testing.T) (lifecycleServer, func(string) string) {
	t.Helper()
	const image = "pulumi-homelab-create-only:debian13"
	if out, err := exec.CommandContext(t.Context(), "docker", "build", "-q", "-t", image, "testdata/debian13-create-only").CombinedOutput(); err != nil {
		t.Fatalf("docker build: %v\n%s", err, out)
	}
	// Keep an exited container until cleanup so a boot failure still has logs.
	out, err := exec.CommandContext(t.Context(), "docker", "run", "-d", "--privileged", "--cgroupns=private",
		"--tmpfs", "/run", "--tmpfs", "/run/lock", "--volume", "/home", image).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	d := createOnlyRootRunner{dockerRunner{id: strings.TrimSpace(string(out))}}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "--volumes", d.id).Run() })
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for {
		stdout, stderr, status, err := d.Run(ctx, "systemctl start systemd-logind.service", nil)
		if status == 0 && err == nil {
			break
		}
		select {
		case <-ctx.Done():
			reportSystemdBootFailure(t, d.id, status, err, stdout, stderr)
		case <-time.After(300 * time.Millisecond):
		}
	}
	s := newServer(t, (&capture{runner: d}).factory)
	if err := s.Configure(p.ConfigureRequest{Args: property.NewMap(homelabServerConfig()).Set("escalation", property.New("none"))}); err != nil {
		t.Fatal(err)
	}
	return s, func(command string) string { return d.sh(t, command) }
}

func reportSystemdBootFailure(t *testing.T, container string, status int, bootErr error, stdout, stderr []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, args := range [][]string{
		{"inspect", "--format", "{{json .State}}", container},
		{"logs", "--tail", "80", container},
		{"exec", container, "systemctl", "status", "--no-pager", "--full", "dbus.service", "systemd-logind.service"},
		{"exec", container, "journalctl", "--boot", "--no-pager", "--lines=100", "-u", "dbus.service", "-u", "systemd-logind.service"},
	} {
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		t.Logf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	t.Fatalf("systemd-logind did not start (exit %d, %v)\n%s\n%s", status, bootErr, stdout, stderr)
}

func checkSeedLifecycle(t *testing.T, s lifecycleServer, typ, id, importID string, inputs, changed property.Map) {
	t.Helper()
	urn := urnOf(typ, "preserve")
	created, err := s.Create(p.CreateRequest{Urn: urn, Properties: inputs})
	if err != nil || created.ID != id {
		t.Fatalf("%s create: %q, %v", typ, created.ID, err)
	}
	read, err := s.Read(p.ReadRequest{Urn: urn, ID: id, Inputs: inputs, Properties: created.Properties})
	if err != nil || read.ID != id || !seedPolicy(read.Properties) {
		t.Fatalf("%s refresh: %q, %v", typ, read.ID, err)
	}
	imported, err := s.Read(p.ReadRequest{Urn: urn, ID: "create-only:" + importID})
	if err != nil || imported.ID != id || !seedPolicy(imported.Inputs) || !seedPolicy(imported.Properties) {
		t.Fatalf("%s import: %q, %v", typ, imported.ID, err)
	}
	if _, err := s.Create(p.CreateRequest{Urn: urn, Properties: inputs, DryRun: true}); err != nil {
		t.Fatalf("%s preview: %v", typ, err)
	}
	after, err := s.Update(p.UpdateRequest{Urn: urn, ID: id, State: read.Properties, Inputs: changed})
	if err != nil {
		t.Fatalf("%s update: %v", typ, err)
	}
	if err := s.Delete(p.DeleteRequest{Urn: urn, ID: id, Properties: after.Properties}); err != nil {
		t.Fatalf("%s delete: %v", typ, err)
	}
}

func TestCreateOnlyAccountInstallerAndUnitsOnDebian13(t *testing.T) {
	s, root := createOnlySystemd(t)
	const (
		home = "/home/seedperson"
		bin  = home + "/.local/bin/tool"
	)
	expect(t, root, `test "$(stat -c %d /)" != "$(stat -c %d /home)" && stat -c '%u:%a' /home`, "0:755\n")
	account := m("name", "seedperson", "home", home, "shell", "/bin/bash", "uid", 1764, "createOnly", true)
	checkSeedLifecycle(t, s, "User", "seedperson", "seedperson", account, account.Set("shell", property.New("/bin/false")))
	expect(t, root, "getent passwd seedperson | cut -d: -f3,6,7", "1764:"+home+":/bin/bash\n")
	expect(t, root, "stat -c '%a:%U' "+home, "700:seedperson\n")

	root("mkdir -p " + home + "/.local/share/tool && printf 'my shell\n' > " + home + "/.bashrc" +
		" && chmod 0666 " + home + "/.bashrc && setfacl -m u:nobody:rw " + home + "/.bashrc" +
		" && printf 'my companion\n' > " + home + "/.local/share/tool/companion" +
		" && chown -R seedperson:seedperson " + home)
	protected := "stat -c '%i %f %u %g %x %y %z %n' " + home + "/.bashrc " + home + "/.local/share/tool/companion" +
		" && getfacl -cp " + home + "/.bashrc"
	before := root(protected)
	installerScript := `set -eu
test "$HOME" != /home/seedperson
if (printf '%s\n' escaped >> /home/seedperson/.bashrc) 2>/dev/null; then exit 90; fi
printf '%s\n' isolated > "$HOME/.bashrc"
printf '%s\n' isolated > "$HOME/.profile"
mkdir -p "$HOME/.local/bin" "$HOME/.local/share/tool" "$HOME/.vendor/versions/v1"
printf '#!/bin/sh\necho seeded\n' > "$HOME/.vendor/versions/v1/executable"
chmod 0755 "$HOME/.vendor/versions/v1/executable"
printf '%s\n' vendor-companion > "$HOME/.local/share/tool/companion"
ln -s "$HOME/.vendor/versions/v1" "$HOME/.vendor/current"
ln -s "$HOME/.vendor/current/executable" "$HOME/.local/bin/tool"`
	install := m("account", "seedperson", "home", home, "bin", bin, "installer", installerScript, "createOnly", true)
	checkSeedLifecycle(t, s, "OfficialInstall", "seedperson:"+bin, "tool@seedperson@"+bin, install,
		install.Set("installer", property.New("exit 91")))
	if after := root(protected); after != before {
		t.Fatalf("installer touched existing home entries or ACLs\nbefore: %s\nafter: %s", before, after)
	}
	expect(t, root, "test ! -e "+home+"/.profile && runuser -u seedperson -- "+bin, "seeded\n")
	expect(t, root, "cat "+home+"/.bashrc "+home+"/.local/share/tool/companion", "my shell\nmy companion\n")

	const runningBody = "[Service]\nExecStart=/bin/sleep infinity\n[Install]\nWantedBy=default.target\n"
	const runningName = "personal-example"
	legacy := m("user", "seedperson", "name", runningName, "unit", runningBody, "mode", "0600")
	if _, err := s.Create(p.CreateRequest{Urn: urnOf("SystemdUserUnit", "existing"), Properties: legacy}); err != nil {
		t.Fatal(err)
	}
	control := "runuser -u seedperson -- env XDG_RUNTIME_DIR=/run/user/1764 systemctl --user "
	unit := home + "/.config/systemd/user/" + runningName + ".service"
	link := home + "/.config/systemd/user/default.target.wants/" + runningName + ".service"
	stats := "stat -c '%i %f %u %g %x %y %z %n' " + unit + " " + link
	expect(t, root, "readlink "+link, unit+"\n")
	pid := root(control + "show -p MainPID --value " + runningName + ".service")
	if strings.TrimSpace(pid) == "0" || pid == "" {
		t.Fatal("fixture is not running")
	}
	before = root(stats)
	only := legacy.Set("createOnly", property.New(true))
	changed := only.Set("unit", property.New(strings.ReplaceAll(runningBody, "sleep infinity", "true"))).
		Set("mode", property.New("0666")).Set("started", property.New(false)).Set("enabled", property.New(false))
	checkSeedLifecycle(t, s, "SystemdUserUnit", "seedperson/"+runningName, "seedperson/"+runningName, only, changed)
	if got := root(stats); got != before {
		t.Fatalf("service file or its enablement link changed\nbefore: %s\nafter: %s", before, got)
	}
	expect(t, root, control+"show -p MainPID --value "+runningName+".service", pid)
	expect(t, root, "cat "+unit, runningBody)

	const freshName = "seeded-example"
	fresh := only.Set("name", property.New(freshName))
	created, err := s.Create(p.CreateRequest{Urn: urnOf("SystemdUserUnit", freshName), Properties: fresh})
	if err != nil || created.ID != "seedperson/"+freshName {
		t.Fatalf("fresh unit did not start: %q, %v", created.ID, err)
	}
	expect(t, root, fmt.Sprintf("test -L %s/.config/systemd/user/default.target.wants/%s.service && %sis-active %s.service",
		home, freshName, control, freshName), "active\n")
}
