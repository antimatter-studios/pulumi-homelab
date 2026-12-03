package homelab

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"

	"github.com/antimatter-studios/pulumi-homelab/provider/journald"
	"github.com/antimatter-studios/pulumi-homelab/provider/remote/remotetest"
)

// Import equals create (#35): against one machine state, a Read with only the import ID returns
// the state a Create of the imported inputs writes. The machine is a scripted fake already in
// the declared state: its probes answer as in the import tests, and anything else (a write) succeeds.

type importCreateCase struct {
	typ, id string
	machine func(t *testing.T) *remotetest.Runner
	// declare are inputs no machine holds, which the program supplies on top of the imported
	// ones (a password, where a secret comes from); unknowable are the state they fill in, which
	// an import cannot know and so is not compared
	declare    func(t *testing.T) map[string]property.Value
	unknowable []string
	issue      int
}

func importCreateCases() []importCreateCase {
	return []importCreateCase{
		{typ: "AuthorizedKey", id: "/home/chris/.ssh/authorized_keys#" + testKeyBody, machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("if [ -f"), reply("700\n600 chris\n#pulumi-homelab#\nssh-ed25519 AAAAother1234567890123456789 other\n"+
				`from="10.0.0.0/24,10.0.1.0/24",restrict ssh-ed25519 `+testKeyBody+" chris@laptop\n", 0), 0)
			return fake
		}},
		{typ: "KernelCmdline", id: "/boot/firmware/cmdline.txt", machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("cmdline.txt"), reply("/boot/firmware/cmdline.txt\nconsole=tty1 root=PARTUUID=x rootwait\n", 0), 0)
			return fake
		}},
		{typ: "ManagedLine", id: "/home/chris/.bashrc#mise-shims", machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2(".bashrc"), reply("a\nexport PATH=\"$HOME/x:$PATH\" # pulumi-homelab:mise-shims\nb\n", 0), 0)
			return fake
		}},
		{typ: "Precondition", id: "true", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().On("true", remotetest.Reply{})
		}},
		{typ: "SshKey", id: "/home/svc/.ssh/id_rsa", machine: func(*testing.T) *remotetest.Runner {
			return sshKeyFake("ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ backup key", "SHA256:rsa")
		}},
		{typ: "SudoRule", id: "backup", machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("sudoers.d/backup"), reply("440 root\n# Managed by Pulumi. Hand edits show up as drift on the next `pulumi up --refresh`.\n"+
				"%backup ALL=(root) NOPASSWD: /usr/bin/borg, /usr/bin/systemctl restart borg\n", 0), 0)
			return fake
		}},
		{typ: "SystemdInstance", id: `garage-offsite@hourly\x2dx.timer`, machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("systemctl cat '\\''garage-offsite@.timer'\\''"), reply("enabled\n#pulumi-homelab#\nactive\n", 0), 0)
			return fake
		}},
		{typ: "Journald", id: "90-logs", machine: func(*testing.T) *remotetest.Runner {
			content := journald.JournaldFile(map[string]string{"Storage": "volatile", "SystemMaxUse": "200M"})
			fake := remotetest.New()
			fake.When(contains2("90-logs.conf"), reply(content+"#pulumi-homelab#effective\n[Journal]\nStorage=volatile\n#pulumi-homelab#persistent\nabsent\n", 0), 0)
			return fake
		}},
		{typ: "Hostname", id: "/etc/hosts", machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("hostnamectl --static"), reply("chrispi\n#pulumi-homelab#now\nchrispi\n#pulumi-homelab#hosts\n127.0.0.1\tlocalhost\n127.0.1.1\tchrispi.lan chrispi\n", 0), 0)
			return fake
		}},
		{typ: "FstabEntry", id: "/mnt/storage", machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("cat > "), reply("", 0), 0)
			fake.When(contains2("findmnt"), reply(`{"filesystems":[{"target":"/mnt/storage","source":"/dev/sda1","fstype":"btrfs","options":"rw"}]}`, 0), 0)
			fake.When(contains2("/etc/fstab"), reply(fstabText, 0), 0)
			return fake
		}},
		{typ: "Swap", id: "/var/swap", machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("/proc/swaps"), reply("Filename Type Size Used Priority\n/var/swap file 2097148 0 -2\n#pulumi-homelab#fstab\n/var/swap none swap sw 0 0\n"+
				"#pulumi-homelab#dphys\nmasked\n#pulumi-homelab#unit\ndphys-swapfile.service masked enabled\n#pulumi-homelab#zram\nno\n", 0), 0)
			return fake
		}},
		{typ: "SshdConfig", id: "90-new", machine: func(*testing.T) *remotetest.Runner {
			fake := remotetest.New()
			fake.When(contains2("90-new.conf"), reply("Include /etc/ssh/sshd_config.d/*.conf\n#pulumi-homelab#drop\n"+
				"# Managed by Pulumi. Hand edits show up as drift on the next `pulumi up --refresh`.\nPasswordAuthentication no\n#pulumi-homelab#effective\npasswordauthentication no\n", 0), 0)
			return fake
		}},
		{typ: "BootConfig", id: "/boot/firmware/config.txt#pi5", machine: func(*testing.T) *remotetest.Runner {
			text := "dtparam=audio=on\n\n[pi5]\n# fast\narm_freq=2400\ndtoverlay=dwc2,dr_mode=host\n"
			fake := remotetest.New()
			fake.When(contains2("cat > "), reply("", 0), 0)
			fake.When(contains2("exit 9; }"), reply("/boot/firmware/config.txt\n"+text, 0), 0)
			fake.When(contains2("vcgencmd"), reply("arm_freq=2400\n", 0), 0)
			fake.When(contains2("cat '\\''/boot/firmware/config.txt'\\''"), reply(text, 0), 0)
			return fake
		}},
		{typ: "Group", id: "storage", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().On("getent group 'storage'", remotetest.Reply{Stdout: "storage:x:1002:admin,player\n"})
		}},
		{typ: "PosixAcl", id: "/mnt/pool", machine: func(*testing.T) *remotetest.Runner {
			onMachine := bareGetfacl + "user:svc:rwx\ngroup:other:r-x\nmask::rwx\ndefault:user::rwx\ndefault:user:svc:rwx\n"
			return remotetest.New().On(poolRead, remotetest.Reply{Stdout: onMachine})
		}},
		{typ: "SambaUser", id: "chris", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("pdbedit -L"), reply("chris:1000:\n", 0), 0)
		}, declare: func(*testing.T) map[string]property.Value {
			return map[string]property.Value{"password": property.New("s3cret").WithSecret(true)}
		}, unknowable: []string{"password", "created"}}, // created: whether the create made the account
		{typ: "SwapPartition", id: "swap-nvme0", machine: func(t *testing.T) *remotetest.Runner {
			return ryzenMachine(t).runner()
		}},
		{typ: "Symlink", id: "/var/log/journal@launcher", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().
				On(journalRead, remotetest.Reply{Code: 8, Stdout: "regular file\n"}).
				On(journalHead, remotetest.Reply{Stdout: "#!/bin/sh\nexec '/opt/t3/0.2/t3' \"$@\"\n"})
		}},
		{typ: "RcloneRemote", id: "jonflix@pass", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("config dump"), reply(`{"jonflix":{"type":"webdav","url":"https://dav.example/","vendor":"other","user":"jon","pass":"is35suLTYDUARoSoPWgX_TeYnQiUhjI_Yw"}}`, 0), 0)
		}},
		{typ: "ManagedFile", id: "/srv/www/page.html", machine: func(*testing.T) *remotetest.Runner {
			disk := &fakeDisk{path: "/srv/www/page.html", content: "one\n", stat: "640 www-data www-data", exists: true}
			fake := disk.runner()
			disk.write(fake, pageFile("one\n"))
			return fake
		}, declare: func(*testing.T) map[string]property.Value {
			return map[string]property.Value{"content": property.New("one\n")}
		}, unknowable: []string{"reloadSystemd", "writtenDigest"}}, // writtenDigest: what the create wrote, for its delete
		{typ: "ProtectedFile", id: "/home/chris/.ssh/id_ed25519", machine: func(*testing.T) *remotetest.Runner {
			const path = "/home/chris/.ssh/id_ed25519"
			return remotetest.New().
				On(asRoot(readProtectedCommand(path, "once")), remotetest.Reply{Stdout: "600 chris chris\n"}).
				On(asRoot(readProtectedCommand(path, "always")), remotetest.Reply{Stdout: digestOf([]byte("k")) + "\n600 chris chris\n"})
		}, declare: func(t *testing.T) map[string]property.Value {
			source := filepath.Join(t.TempDir(), "key")
			if err := os.WriteFile(source, []byte("k"), 0o600); err != nil {
				t.Fatal(err)
			}
			return map[string]property.Value{"source": fileSource(source)}
		}, unknowable: []string{"source", "enforce", "digest", "writtenDigest"}}, // digest is "seeded" under the default enforce
		{typ: "User", id: "chris", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().On("getent passwd 'chris' && id -nG 'chris' && id -gn 'chris'",
				remotetest.Reply{Stdout: "chris:x:1000:1000:Chris:/home/chris:/bin/bash\nchris media sudo\nchris\n"})
		}},
		{typ: "AptPackage", id: "curl", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("dpkg-query"), reply("installed 8.14.1-2", 0), 0)
		}},
		// the id names no packages, so an import declares none, and neither does the create
		{typ: "AptPackages", id: "apt-packages", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New()
		}},
		{typ: "DebPackage", id: "tool", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("dpkg-query"), reply("installed 1.0", 0), 0)
		}},
		{typ: "GitCheckout", id: "/srv/repo", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("rev-parse HEAD"), reply(strings.Repeat("a", 40)+"\n#pulumi-homelab#origin\nhttps://x/repo.git\n", 0), 0)
		}},
		{typ: "SystemdUnit", id: "t3code", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("systemctl show"), reply("UnitFileState=enabled ActiveState=active 644\n[Service]\nExecStart=/bin/true\n", 0), 0)
		}},
		{typ: "SystemdUserUnit", id: "t3code/t3code", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("systemctl --user show"), reply("linger\n/home/t3code/.config/systemd/user/t3code.service\nUnitFileState=enabled ActiveState=active \n644\n#pulumi-homelab#\n[Service]\nExecStart=/bin/true\n", 0), 0)
		}},
		// an archive's source and an installer's script are on no machine: the program declares them
		{typ: "Archive", id: "mise@/opt/mise/1.0@/opt/mise/current", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("test -d '\\''/opt/mise/current'\\''"),
				reply("present\n"+ownerMarker+"\nroot:root\n"+versionMarker+"\n", 0), 0)
		}, declare: func(*testing.T) map[string]property.Value {
			return map[string]property.Value{
				"url": property.New("https://x/mise.tar.xz"), "sha256": property.New(strings.Repeat("a", 64)),
				"binary": property.New("bin/mise"), "healthCommand": property.New("{}/bin/mise --version"), "strip": property.New(1.0),
			}
		}, unknowable: []string{"url", "sha256", "binary", "healthCommand", "strip", "format"}},
		{typ: "OfficialInstall", id: "install-claude@t3code@/mnt/storage/t3code/.local/bin/claude", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("claude'\\'' --version"), reply("2.1.3\n", 0), 0)
		}, declare: func(*testing.T) map[string]property.Value {
			return map[string]property.Value{
				"home": property.New("/mnt/storage/t3code"), "installer": property.New("curl -fsSL https://claude.ai/install.sh | bash"),
			}
		}, unknowable: []string{"home", "installer"}},
	}
}

func TestImportEqualsCreate(t *testing.T) {
	for _, c := range importCreateCases() {
		t.Run(c.typ, func(t *testing.T) {
			if c.issue != 0 {
				t.Skipf("import and create differ: antimatter-studios/pulumi-homelab#%d", c.issue)
			}
			fake := c.machine(t)
			fake.When(func(string) bool { return true }, reply("", 0), 0)
			s := configured(t, fake)
			imported, err := s.Read(p.ReadRequest{ID: c.id, Urn: urnOf(c.typ, "imported")})
			if err != nil || imported.ID == "" {
				t.Fatalf("import of %s: %+v %v", c.id, imported, err)
			}
			inputs := imported.Inputs
			if c.declare != nil {
				for k, v := range c.declare(t) {
					inputs = inputs.Set(k, v)
				}
			}
			created, err := s.Create(p.CreateRequest{Urn: urnOf(c.typ, "created"), Properties: inputs})
			if err != nil {
				t.Fatalf("create of the imported inputs %v: %v\n%v", imported.Inputs, err, fake.Commands())
			}
			if created.ID != imported.ID {
				t.Errorf("create's id %q, import's %q", created.ID, imported.ID)
			}
			for _, k := range mapDiff(imported.Properties, created.Properties) {
				if slices.Contains(c.unknowable, k) {
					continue
				}
				t.Errorf("%s: import %v, create %v", k, imported.Properties.Get(k), created.Properties.Get(k))
			}
		})
	}
}

// mapDiff are the keys whose values differ between a and b, either missing counting as null.
func mapDiff(a, b property.Map) []string {
	var out []string
	keys := append(slices.Collect(a.Keys()), slices.Collect(b.Keys())...)
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		if !a.Get(k).Equals(b.Get(k)) {
			out = append(out, k)
		}
	}
	return out
}

// The same, from the other end, for types whose fakes are machines that change as the provider
// writes: a Create, then a Read with only its ID against the machine it left, returns its state.
type createImportCase struct {
	typ     string
	inputs  property.Map
	machine func() *remotetest.Runner
	// as above: what only the declaration or the create itself can know
	unknowable []string
	issue      int
}

func createImportCases() []createImportCase {
	return []createImportCase{
		{typ: "SshTunnel", unknowable: []string{"writtenDigest"}, inputs: tunnelInputs(testTunnel.Forwards...), machine: func() *remotetest.Runner {
			return (&fakeTunnelMachine{identity: true, known: true}).runner(testTunnel.Unit, testTunnel)
		}},
		{typ: "Directory", inputs: property.NewMap(map[string]property.Value{
			"path": property.New("/srv/shared"), "mode": property.New("2775"), "owner": property.New("root"), "group": property.New("staff"),
		}), machine: func() *remotetest.Runner {
			fake := remotetest.New()
			statOut := ""
			fake.When(func(c string) bool { return c == sharedRead }, func(string) remotetest.Reply {
				if statOut == "" {
					return remotetest.Reply{Code: 9}
				}
				return remotetest.Reply{Stdout: statOut}
			}, 0)
			fake.When(func(c string) bool { return c == sharedApply }, func(string) remotetest.Reply {
				statOut = "directory|2775|root|staff\n"
				return remotetest.Reply{}
			}, 0)
			return fake
		}},
		// created says the create made the section, which an import cannot know
		{typ: "SambaShare", unknowable: []string{"created"}, inputs: property.NewMap(map[string]property.Value{
			"share": property.New("photos"), "path": property.New("/mnt/photos"), "config": property.New(smbConf),
			"settings": property.New(property.NewMap(map[string]property.Value{"read only": property.New("no"), "guest ok": property.New("no")})),
		}), machine: func() *remotetest.Runner {
			return (&fakeSamba{conf: baseConf + "[after]\n   x = y\n", parses: true}).runner()
		}},
		// apply is how the program wants a change applied: in no file
		{typ: "SambaSetting", unknowable: []string{"apply"}, inputs: property.NewMap(map[string]property.Value{
			"share": property.New("global"), "key": property.New("netbios name"), "value": property.New("homelab"),
			"apply": property.New("nmbd"), "config": property.New(smbConf),
		}), machine: func() *remotetest.Runner {
			return (&fakeSamba{conf: baseConf, parses: true}).runner()
		}},
	}
}

func TestCreateThenImportReadsTheSameState(t *testing.T) {
	for _, c := range createImportCases() {
		t.Run(c.typ, func(t *testing.T) {
			if c.issue != 0 {
				t.Skipf("import and create differ: antimatter-studios/pulumi-homelab#%d", c.issue)
			}
			s := configured(t, c.machine())
			created, err := s.Create(p.CreateRequest{Urn: urnOf(c.typ, "created"), Properties: c.inputs})
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			imported, err := s.Read(p.ReadRequest{ID: created.ID, Urn: urnOf(c.typ, "imported")})
			if err != nil || imported.ID != created.ID {
				t.Fatalf("import of %s: %+v %v", created.ID, imported, err)
			}
			for _, k := range mapDiff(imported.Properties, created.Properties) {
				if !slices.Contains(c.unknowable, k) {
					t.Errorf("%s: import %v, create %v", k, imported.Properties.Get(k), created.Properties.Get(k))
				}
			}
		})
	}
}

// Every resource type the provider registers is importable, and has a case in one of the two tests.
func TestImportEqualsCreateCoversEveryResource(t *testing.T) {
	covered := map[string]bool{}
	for _, c := range importCreateCases() {
		covered[c.typ] = true
	}
	for _, c := range createImportCases() {
		covered[c.typ] = true
	}
	for _, c := range replaceCases() {
		if !covered[c.name()] {
			t.Errorf("no import-equals-create case for %s", c.name())
		}
	}
}
