//go:build integration

package homelab

import (
	"slices"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

// Read of each resource type against a real Debian 13 container, three ways (issue #35):
//
//   - present: created, then read, the state comes back as Create returned it;
//   - drifted: changed on the machine by hand, the read state shows the change;
//   - absent:  removed on the machine by hand, Read reports it gone (an empty ID).
//
// Types not covered here, because a container cannot give them what their Read looks at:
//
//   - SystemdUnit, SystemdInstance, SshTunnel: their state is what systemctl show reports about a
//     loaded unit (UnitFileState, ActiveState, MainPID, NRestarts), which needs systemd as PID 1.
//   - Journald: its create and delete restart systemd-journald, and its effective settings are
//     systemd's own merged configuration; needs systemd as PID 1.
//   - Hostname: set with hostnamectl (systemd-hostnamed) and changing the kernel's hostname, which an
//     unprivileged container cannot do; its Read also never reports it absent, by design.
//   - Swap, SwapPartition: swapon/swapoff act on the host kernel's swap (a container shares it, and
//     must not touch it), and SwapPartition needs a real block device and partition table.
//
// Precondition and SambaUser have no state beyond existence, so they have no drifted case: a
// precondition whose check fails, or a Samba user taken out of passdb, is the absent case.

// readCase is one type's three reads. setup runs as root before the create; drift and remove run
// as root between reads. key is the state property the drift shows in; want, when set, is its
// expected value after the drift (otherwise it only has to differ from the created state).
type readCase struct {
	typ, setup     string
	inputs         property.Map
	drift, key     string
	want           any
	remove         string
	absentKeeps    string // the resource survives removal by design; this key shows what is gone
	absentWant     any
	skipDrift      string
	skipAbsent     string
	skipPresent    string
	presentIgnores []string // keys a read legitimately refreshes from the machine
}

func readThreeWays(t *testing.T, s lifecycleServer, root func(string) string, c readCase) {
	t.Helper()
	if c.setup != "" {
		root(c.setup)
	}
	urn := urnOf(c.typ, "read")
	created, err := s.Create(p.CreateRequest{Urn: urn, Properties: c.inputs})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	read := func(t *testing.T) p.ReadResponse {
		t.Helper()
		got, err := s.Read(p.ReadRequest{ID: created.ID, Urn: urn, Properties: created.Properties, Inputs: c.inputs})
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return got
	}
	t.Run("present", func(t *testing.T) {
		if c.skipPresent != "" {
			t.Skip(c.skipPresent)
		}
		got := read(t)
		if got.ID != created.ID {
			t.Fatalf("read id %q, want %q", got.ID, created.ID)
		}
		if diff := differing(created.Properties, got.Properties, c.presentIgnores); len(diff) > 0 {
			t.Fatalf("read state differs from the created state in %v\ncreated %v\nread    %v", diff, created.Properties, got.Properties)
		}
	})
	t.Run("drifted", func(t *testing.T) {
		if c.skipDrift != "" {
			t.Skip(c.skipDrift)
		}
		root(c.drift)
		got := read(t)
		if got.ID != created.ID {
			t.Fatalf("read id %q, want %q", got.ID, created.ID)
		}
		before, after := created.Properties.Get(c.key), got.Properties.Get(c.key)
		if c.want != nil {
			if want := toValue(c.want); !after.Equals(want) {
				t.Fatalf("%s after the drift is %v, want %v", c.key, after, want)
			}
		} else if after.Equals(before) {
			t.Fatalf("%s did not change after the drift: %v", c.key, after)
		}
	})
	t.Run("absent", func(t *testing.T) {
		if c.skipAbsent != "" {
			t.Skip(c.skipAbsent)
		}
		root(c.remove)
		got := read(t)
		if c.absentKeeps != "" {
			if got.ID != created.ID {
				t.Fatalf("read id %q, want %q kept", got.ID, created.ID)
			}
			if after := got.Properties.Get(c.absentKeeps); !after.Equals(toValue(c.absentWant)) {
				t.Fatalf("%s after removal is %v, want %v", c.absentKeeps, after, c.absentWant)
			}
			return
		}
		if got.ID != "" {
			t.Fatalf("read of a removed %s gave id %q, want it gone\nstate %v", c.typ, got.ID, got.Properties)
		}
	})
}

// differing lists the keys whose values are not the same in both maps, ignoring the given ones.
// Secretness is not compared here: the engine marks schema secrets itself. That Create and Read
// mark them alike is asserted by TestRcloneRemoteCreateAndReadMarkSecretsAlike (#166).
func differing(a, b property.Map, ignore []string) []string {
	var out []string
	for _, k := range append(slices.Collect(a.Keys()), slices.Collect(b.Keys())...) {
		if slices.Contains(ignore, k) || slices.Contains(out, k) {
			continue
		}
		if !a.Get(k).WithSecret(false).Equals(b.Get(k).WithSecret(false)) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// The system resources, as the unprivileged chris with sudo, all in one container: each case uses
// its own paths and names.
func TestReadOnDebian13(t *testing.T) {
	s, root := onDebian(t)
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIabcdefghijklmnopqrstuv laptop"
	secret := property.New(map[string]property.Value{"kind": property.New("exec"),
		"argv": property.New([]property.Value{property.New("printf"), property.New("secret")})})
	for _, c := range []readCase{
		{typ: "Group", inputs: m("name", "media", "gid", 2001),
			drift: "groupmod -g 2002 media", key: "gid", want: 2002, remove: "groupdel media"},
		{typ: "Directory", setup: "mkdir -p /srv", inputs: m("path", "/srv/dir", "mode", "0750", "owner", "chris", "group", "chris"),
			drift: "chmod 0700 /srv/dir", key: "mode", want: "0700", remove: "rmdir /srv/dir"},
		{typ: "Symlink", setup: "mkdir -p /srv", inputs: m("path", "/srv/link", "target", "/etc/hostname"),
			drift: "ln -sfn /etc/hosts /srv/link", key: "target", want: "/etc/hosts", remove: "rm /srv/link"},
		{typ: "User", inputs: m("name", "svc", "shell", "/usr/sbin/nologin", "uid", 995),
			drift: "usermod -s /bin/sh svc", key: "shell", want: "/bin/sh", remove: "userdel svc"},
		{typ: "SudoRule", inputs: m("user", "chris", "passwordless", true, "commands", []string{"/usr/bin/true"}, "file", "backup", "directory", "/etc/sudoers.d"),
			drift: "sed -i 's#/usr/bin/true#/usr/bin/false#' /etc/sudoers.d/backup", key: "content", remove: "rm /etc/sudoers.d/backup"},
		{typ: "AuthorizedKey", inputs: m("user", "chris", "key", key),
			drift: "chmod 0644 /home/chris/.ssh/authorized_keys", key: "mode", want: "0644", remove: "sed -i '/laptop$/d' /home/chris/.ssh/authorized_keys"},
		{typ: "SshKey", inputs: m("path", "/home/chris/.ssh/id_read", "comment", "read", "owner", "chris", "group", "chris"),
			drift: "chmod 0640 /home/chris/.ssh/id_read", key: "privateMode", want: "0640", remove: "rm /home/chris/.ssh/id_read /home/chris/.ssh/id_read.pub"},
		{typ: "ManagedLine", inputs: m("path", "/home/chris/.profile", "line", "export READ=1", "marker", "read"),
			drift: "sed -i 's/export READ=1/export READ=2/' /home/chris/.profile", key: "actual",
			// as the TypeScript's read: the marked line taken out by hand is drift (actual comes back
			// empty and the next up puts it back); only the file gone is the resource gone
			remove: "rm /home/chris/.profile"},
		{typ: "KernelCmdline", setup: "mkdir -p /boot/firmware && echo 'console=tty1 root=PARTUUID=x rootwait' > /boot/firmware/cmdline.txt",
			inputs: m("flags", []string{"cgroup_memory=1"}),
			drift:  "sed -i 's/ cgroup_memory=1/ quiet/' /boot/firmware/cmdline.txt", key: "cmdline", want: "console=tty1 root=PARTUUID=x rootwait quiet",
			remove: "rm /boot/firmware/cmdline.txt"},
		{typ: "FstabEntry", setup: "printf 'PARTUUID=1-02 / ext4 defaults 0 1\\n' > /etc/fstab.read",
			inputs: m("source", "UUID=abcd", "target", "/mnt/data", "type", "ext4", "options", []string{"defaults"}, "file", "/etc/fstab.read"),
			drift:  "sed -i 's#/mnt/data ext4 defaults#/mnt/data ext4 defaults,noatime#' /etc/fstab.read", key: "line", want: "UUID=abcd /mnt/data ext4 defaults,noatime 0 0",
			remove: "sed -i '\\#/mnt/data#d' /etc/fstab.read"},
		// The drift shows only in what the firmware reports (vcgencmd get_config), which a container
		// has not got: the stand-in reports the integer settings of config.txt's [pi5] section.
		{typ: "BootConfig", setup: "mkdir -p /boot/firmware && printf 'dtparam=audio=on\\n\\n[pi5]\\narm_freq=2400\\n' > /boot/firmware/config.txt && " +
			`cat > /usr/local/bin/vcgencmd <<'X'
#!/bin/sh
sed -n '/^\[pi5\]/,$p' /boot/firmware/config.txt | grep -E '^[a-z_]+=[0-9]+$'
X
chmod 755 /usr/local/bin/vcgencmd`,
			inputs: m("section", "pi5", "settings", m("arm_boost", true)),
			drift:  "sed -i 's/^arm_boost=1$/arm_boost=0/' /boot/firmware/config.txt", key: "effective",
			remove: "rm /boot/firmware/config.txt"},
		{typ: "Precondition", setup: "touch /root/flag", inputs: m("check", "test -f /root/flag", "message", "create /root/flag", "root", true),
			skipDrift: "a precondition has no state beyond its check passing; a failing check is the absent case",
			remove:    "rm /root/flag"},
		{typ: "ManagedFile", setup: "mkdir -p /srv", inputs: m("path", "/srv/file", "content", "one\n", "mode", "0644", "owner", "chris", "group", "chris"),
			drift: "echo two > /srv/file", key: "digest", remove: "rm /srv/file"},
		{typ: "ProtectedFile", inputs: property.NewMap(map[string]property.Value{"path": property.New("/home/chris/read-token"), "source": secret,
			"owner": property.New("chris"), "group": property.New("chris"), "enforce": property.New("always")}),
			drift: "chmod 0640 /home/chris/read-token", key: "mode", want: "0640", remove: "rm /home/chris/read-token"},
	} {
		t.Run(c.typ, func(t *testing.T) { readThreeWays(t, s, root, c) })
	}
}

// PosixAcl needs setfacl and getfacl, and the Samba types the stand-ins for testparm and
// smbcontrol: the shell image with shims.
func TestReadAclAndSambaOnDebian13(t *testing.T) {
	d := startDebianShell(t)
	shims(t, d)
	d.sh(t, `cat > /usr/local/bin/pdbedit <<'X'
#!/bin/sh
cat /var/lib/samba-users 2>/dev/null
exit 0
X
cat > /usr/local/bin/smbpasswd <<'X'
#!/bin/sh
for last; do :; done
echo "$last:1000:" >> /var/lib/samba-users
X
chmod 755 /usr/local/bin/pdbedit /usr/local/bin/smbpasswd`)
	s := realServer(t, d)
	root := func(command string) string { return d.sh(t, command) }
	for _, c := range []readCase{
		{typ: "PosixAcl", setup: "mkdir -p /srv/acl", inputs: property.NewMap(map[string]property.Value{
			"path": property.New("/srv/acl"), "entries": entriesValue([3]string{"user", "chris", "rwx"})}),
			drift: "setfacl -m user:chris:r-x /srv/acl", key: "actual", remove: "rm -rf /srv/acl"},
		{typ: "SambaShare", inputs: property.NewMap(map[string]property.Value{
			"share": property.New("photos"), "path": property.New("/mnt/photos"), "config": property.New(smbConf),
			"settings": property.New(property.NewMap(map[string]property.Value{"read only": property.New("no")})),
		}),
			drift: "sed -i 's/read only = no/read only = yes/' " + smbConf, key: "actual",
			remove: `awk '/^\[/ {skip = ($0 == "[photos]")} !skip' ` + smbConf + ` > /tmp/smb && cat /tmp/smb > ` + smbConf},
		{typ: "SambaSetting", inputs: m("share", "global", "key", "server string", "value", "homelab", "config", smbConf),
			drift: "sed -i 's/server string = homelab/server string = other/' " + smbConf, key: "actual", want: "other",
			remove: "sed -i '/server string/d' " + smbConf},
		{typ: "SambaUser", inputs: property.NewMap(map[string]property.Value{"name": property.New("chris"), "password": property.New("pw").WithSecret(true)}),
			skipDrift: "a Samba user has no state beyond existing; one taken out of passdb is the absent case",
			remove:    ": > /var/lib/samba-users"},
	} {
		t.Run(c.typ, func(t *testing.T) { readThreeWays(t, s, root, c) })
	}
}

func TestReadSshdConfigOnDebian13(t *testing.T) {
	s, root := onRunningSshd(t)
	readThreeWays(t, s, root, readCase{typ: "SshdConfig",
		inputs: m("file", "90-read", "directory", sshdDirectory, "config", sshdConfig,
			"settings", m("clientAliveInterval", 15)),
		drift: "sed -i 's/ClientAliveInterval 15/ClientAliveInterval 45/' /etc/ssh/sshd_config.d/90-read.conf", key: "effective",
		remove: "rm /etc/ssh/sshd_config.d/90-read.conf"})
}

// The package and install types, as root in the image with git, curl and dpkg-deb.
func TestReadPackagesOnDebian13(t *testing.T) {
	mach := debian13(t)
	s := newServer(t, (&capture{runner: mach.runner}).factory)
	if err := s.Configure(p.ConfigureRequest{Args: property.NewMap(with(homelabServerConfig(), "escalation", property.New("none")))}); err != nil {
		t.Fatal(err)
	}
	root := func(command string) string { return sh(t, mach, command) }

	root(`git init -q --bare /srv/origin.git && git clone -q /srv/origin.git /tmp/seed && cd /tmp/seed &&
		echo one > a && git add -A && git commit -qm one && git push -q origin main &&
		echo two > a && git commit -qam two && git push -q origin main`)
	first := strings.TrimSpace(root("git -C /tmp/seed rev-parse HEAD~1"))
	second := strings.TrimSpace(root("git -C /tmp/seed rev-parse HEAD"))

	root(`useradd -m svc && mkdir -p /src/widget-1.0/bin && printf '#!/bin/sh\necho "widget 1.0.3"\n' > /src/widget-1.0/bin/widget &&
		chmod +x /src/widget-1.0/bin/widget && tar -C /src -czf /src/widget.tar.gz widget-1.0`)
	widgetSum := strings.Fields(root("sha256sum /src/widget.tar.gz"))[0]

	root(`mkdir -p /build/demo/DEBIAN /build/demo/usr/bin && printf '#!/bin/sh\necho demo\n' > /build/demo/usr/bin/demo &&
		chmod +x /build/demo/usr/bin/demo && printf 'Package: pulumi-demo\nVersion: 1.2.3\nArchitecture: all\nMaintainer: t <t@example.com>\nDescription: demo\n' > /build/demo/DEBIAN/control &&
		dpkg-deb -b /build/demo /build/demo.deb >/dev/null &&
		sed -i 's/Version: 1.2.3/Version: 1.2.4/' /build/demo/DEBIAN/control && dpkg-deb -b /build/demo /build/demo-v2.deb >/dev/null`)
	debSum := strings.Fields(root("sha256sum /build/demo.deb"))[0]

	root("useradd -m vendor-test")
	const bin = "/home/vendor-test/.local/bin/demo"

	for _, c := range []readCase{
		{typ: "GitCheckout", inputs: m("url", "file:///srv/origin.git", "path", "/srv/read", "commit", first),
			drift: "git -C /srv/read checkout -q " + second, key: "head", want: second, remove: "rm -rf /srv/read"},
		{typ: "Archive", inputs: m("name", "widget", "url", "file:///src/widget.tar.gz", "sha256", widgetSum, "prefix", "/opt/widget/1.0",
			"link", "/opt/widget/current", "binary", "bin/widget", "versionCommand", "{}/bin/widget", "strip", 1, "owner", "svc", "group", "svc"),
			drift: "chown -R root:root /opt/widget/1.0", key: "owner", want: "root", remove: "rm -rf /opt/widget"},
		{typ: "OfficialInstall", inputs: m("account", "vendor-test", "home", "/home/vendor-test", "bin", bin,
			"installer", `mkdir -p .local/bin && printf '#!/bin/sh\nprintf "demo 1.2.3\\n"\n' > .local/bin/demo && chmod +x .local/bin/demo`),
			drift: `printf '#!/bin/sh\nprintf "demo 1.2.4\\n"\n' > ` + bin, key: "version", want: "demo 1.2.4", remove: "rm " + bin},
		{typ: "DebPackage", inputs: m("name", "pulumi-demo", "url", "file:///build/demo.deb", "sha256", debSum),
			drift: "dpkg -i /build/demo-v2.deb >/dev/null", key: "version", want: "1.2.4", remove: "dpkg -P pulumi-demo >/dev/null"},
		{typ: "AptPackage", inputs: m("name", "hello", "update", true),
			drift: "apt-mark auto hello >/dev/null", key: "manual", want: false, remove: "apt-get purge -y -qq hello >/dev/null"},
		// A package list is a declaration, not a thing on the machine: a package removed by hand
		// shows as missing, and the resource stays (as the TypeScript's read did).
		{typ: "AptPackages", inputs: m("present", []string{"hello"}),
			drift: "apt-mark auto hello >/dev/null", key: "auto", want: []string{"hello"},
			remove: "apt-get purge -y -qq hello >/dev/null", absentKeeps: "missing", absentWant: []string{"hello"}},
		{typ: "RcloneRemote", setup: "DEBIAN_FRONTEND=noninteractive apt-get install -y -qq rclone >/dev/null",
			inputs: m("remote", "store", "type", "local", "settings", map[string]string{"copy_links": "true"}, "config", "/etc/rclone-read.conf"),
			drift:  "sed -i 's/copy_links = true/copy_links = false/' /etc/rclone-read.conf", key: "settings", want: map[string]string{"copy_links": "false"},
			remove: "rclone config delete store --config /etc/rclone-read.conf"},
	} {
		t.Run(c.typ, func(t *testing.T) { readThreeWays(t, s, root, c) })
	}
}
