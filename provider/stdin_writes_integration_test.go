//go:build integration

package homelab

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/antimatter-studios/pulumi-homelab/provider/remote"
)

// recordingRunner passes every command through and remembers what was sent as the command line.
type recordingRunner struct {
	inner    remote.Runner
	mu       sync.Mutex
	commands []string
}

func (r *recordingRunner) Run(ctx context.Context, command string, stdin []byte) ([]byte, []byte, int, error) {
	r.mu.Lock()
	r.commands = append(r.commands, command)
	r.mu.Unlock()
	return r.inner.Run(ctx, command, stdin)
}

// Linux refuses a single argument longer than this (MAX_ARG_STRLEN on 4K-page kernels), and sshd
// hands the whole command to the shell as one argument.
const maxArgument = 128 * 1024

// hostileContent is larger than one argument may be and holds what a here-document could not:
// a line that is exactly the old terminator, followed by shell that must never run.
func hostileContent(canary string) string {
	filler := strings.Repeat("# 'quoted' \"double\" $HOME `uname` \\ é\n", 4000)
	return "# start\nPULUMI_EOF\ntouch " + canary + "\n$(touch " + canary + ")\n" + filler + "# end"
}

// Every write path sends its content on stdin: the bytes on disk are exactly the content (plus the
// final newline), nothing in the content runs, and no command line carries the content or comes
// near the argument limit. Run for both escalations that feed stdin differently.
func TestEveryWriteSendsContentOnStdin(t *testing.T) {
	const canary = "/tmp/content-was-executed"
	content := hostileContent(canary)
	if len(content) <= maxArgument {
		t.Fatalf("content is %d bytes; it must exceed one argument", len(content))
	}
	// sudoers and sshd parse what they are given, so they get comments only, still over the limit
	commentOnly := "# start\n" + strings.Repeat("# 'quoted' $(touch "+canary+") `x` \\\n", 4000) + "# end"

	for _, escalation := range []string{"sudo", "sudo-password"} {
		t.Run(escalation, func(t *testing.T) {
			d := startDebianShell(t)
			shims(t, d)
			d.sh(t, `printf '#!/bin/sh\nexit 0\n' > /usr/local/bin/hostnamectl && chmod 755 /usr/local/bin/hostnamectl
mkdir -p /srv/w /etc/systemd/system /etc/systemd/journald.conf.d && printf '127.0.0.1 localhost\n' > /srv/w/hosts`)
			rec := &recordingRunner{inner: d}
			cfg := realMachineConfig()
			cfg.Escalation, cfg.SudoPassword = escalation, "unused-under-NOPASSWD"
			m := &machine{runner: rec, cfg: cfg}
			ctx := t.Context()
			body := []byte(fileBody(content))

			cases := []struct {
				name, path, want string
				write            func() error
			}{
				{"plain rewrite (fstab, boot config, cmdline, managed line)", "/srv/w/plain", fileBody(content), func() error {
					_, err := m.feed(ctx, writeFromStdin(shellQuote("/srv/w/plain")), body)
					return err
				}},
				{"authorized keys", "/srv/w/ssh/authorized_keys", fileBody(content), func() error {
					_, err := m.feed(ctx, authorizedWriteCommand("/srv/w/ssh/authorized_keys", "chris"), body)
					return err
				}},
				{"journald", "/etc/systemd/journald.conf.d/90-test.conf", fileBody(content), func() error {
					_, err := m.feed(ctx, journaldApplyCommand("90-test", "/etc/systemd/journald.conf.d"), body)
					return err
				}},
				{"samba", "/srv/w/smb.conf", fileBody(content), func() error {
					_, err := m.feed(ctx, sambaApplyCommand("/srv/w/smb.conf"), body)
					return err
				}},
				{"sudoers", "/srv/w/sudoers.d/test", fileBody(commentOnly), func() error {
					d.sh(t, "mkdir -p /srv/w/sudoers.d")
					_, err := m.feed(ctx, sudoApplyCommand("test", "/srv/w/sudoers.d"), []byte(fileBody(commentOnly)))
					return err
				}},
				{"tunnel unit", "/etc/systemd/system/t.service", fileBody(content), func() error {
					_, err := m.feed(ctx, writeCommand("t", "/etc/systemd/system/t.service"), body)
					return err
				}},
				{"systemd unit", "/etc/systemd/system/u.service", fileBody(content), func() error {
					command, data := unitApplyCommand(SystemdUnitState{Name: "u", Directory: "/etc/systemd/system", Unit: content, Mode: "0644"}, nil)
					_, err := m.apply(ctx, command, data)
					return err
				}},
				{"hosts", "/srv/w/hosts", fileBody(content), func() error {
					command, data := hostnameSettleCommand("h", "/srv/w/hosts", "127.0.0.1 localhost\n", content, false)
					_, err := m.apply(ctx, command, data)
					return err
				}},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					rec.mu.Lock()
					rec.commands = nil
					rec.mu.Unlock()
					if err := c.write(); err != nil {
						t.Fatal(err)
					}
					if got := d.sh(t, "sha256sum < "+shellQuote(c.path)); !strings.HasPrefix(got, digestOf([]byte(c.want))) {
						t.Fatalf("%s on disk differs from the content sent", c.path)
					}
					if out := d.sh(t, "ls "+canary+" 2>/dev/null || true"); out != "" {
						t.Fatal("content was executed as shell")
					}
					for _, command := range rec.commands {
						if len(command) > maxArgument/8 || strings.Contains(command, "'quoted'") {
							t.Fatalf("a command line carries content (%d bytes)", len(command))
						}
					}
				})
			}
		})
	}
}

// The sshd drop-in goes in over stdin too, larger than one argument, under both escalations, and
// sshd still answers afterwards.
func TestSshdDropInSentOnStdin(t *testing.T) {
	const canary = "/tmp/content-was-executed"
	content := "# start\n" + strings.Repeat("# 'quoted' $(touch "+canary+") `x` \\\n", 4000) + "MaxAuthTries 4\n"
	if len(content) <= maxArgument {
		t.Fatalf("content is %d bytes; it must exceed one argument", len(content))
	}
	for _, escalation := range []string{"sudo", "sudo-password"} {
		t.Run(escalation, func(t *testing.T) {
			d := startSshd(t)
			rec := &recordingRunner{inner: d}
			cfg := realMachineConfig()
			cfg.Escalation, cfg.SudoPassword = escalation, "unused-under-NOPASSWD"
			m := &machine{runner: rec, cfg: cfg}
			const target = "/etc/ssh/sshd_config.d/90-big.conf"
			if err := changeSshd(t.Context(), m, target, "/etc/ssh/sshd_config.d", "/etc/ssh/sshd_config", &content); err != nil {
				t.Fatal(err)
			}
			if got := d.sh(t, "sha256sum < "+target); !strings.HasPrefix(got, digestOf([]byte(content))) {
				t.Fatal("the drop-in on disk differs from the content sent")
			}
			if out := d.sh(t, "ls "+canary+" 2>/dev/null || true"); out != "" {
				t.Fatal("content was executed as shell")
			}
			if got := d.sh(t, "sshd -T | grep -i '^maxauthtries'"); strings.TrimSpace(got) != "maxauthtries 4" {
				t.Fatalf("sshd -T says %q", got)
			}
			if got := d.sh(t, `timeout 5 bash -c 'exec 3<>/dev/tcp/127.0.0.1/22 && head -n 1 <&3'`); !strings.HasPrefix(got, "SSH-2.0-") {
				t.Fatalf("sshd does not answer: %q", got)
			}
			for _, command := range rec.commands {
				if len(command) > maxArgument/2 || strings.Contains(command, "'quoted'") {
					t.Fatalf("a command line carries content (%d bytes)", len(command))
				}
			}
		})
	}
}
