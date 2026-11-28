package homelab

import (
	"os"
	"path/filepath"
	"slices"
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
		{typ: "Group", id: "storage", issue: 160, machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().On("getent group 'storage'", remotetest.Reply{Stdout: "storage:x:1002:admin,player\n"})
		}},
		{typ: "PosixAcl", id: "/mnt/pool", issue: 161, machine: func(*testing.T) *remotetest.Runner {
			onMachine := bareGetfacl + "user:svc:rwx\ngroup:other:r-x\nmask::rwx\ndefault:user::rwx\ndefault:user:svc:rwx\n"
			return remotetest.New().On(poolRead, remotetest.Reply{Stdout: onMachine})
		}},
		{typ: "SambaUser", id: "chris", machine: func(*testing.T) *remotetest.Runner {
			return remotetest.New().When(contains2("pdbedit -L"), reply("chris:1000:\n", 0), 0)
		}, declare: func(*testing.T) map[string]property.Value {
			return map[string]property.Value{"password": property.New("s3cret").WithSecret(true)}
		}, unknowable: []string{"password", "created"}},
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
		}, unknowable: []string{"reloadSystemd", "writtenDigest"}},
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
		}, unknowable: []string{"source", "enforce", "digest", "writtenDigest"}},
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
