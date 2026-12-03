package homelab

import (
	"strings"
	"testing"
)

func TestUnitApplyChanges(t *testing.T) {
	const base = "[Service]\nEnvironment=FOO=one\nEnvironment=BAR=two\nExecStart=/bin/true\n[Install]\nWantedBy=default.target\n"
	const continued = "[Service]\nExecStart=/bin/echo \\\nhello\n"

	for _, manager := range []string{"system", "user"} {
		t.Run(manager, func(t *testing.T) {
			for _, tc := range []struct {
				name, before, after string
				modeOnly, rewrite   bool
				action              string
			}{
				{name: "comments blank lines and trailing whitespace", before: base,
					after: "# heading \\\n\n" + strings.Replace(base, "Environment=FOO=one\n", "Environment=FOO=one \t\n \t; note\n", 1), rewrite: true},
				{name: "comments in a continuation", before: continued,
					after: strings.Replace(continued, "hello", "  # explanation \\\n  ; another comment\nhello", 1), rewrite: true},
				{name: "mode only", before: base, after: base, modeOnly: true},
				{name: "mode only without a final newline", before: strings.TrimSuffix(base, "\n"), after: strings.TrimSuffix(base, "\n"), modeOnly: true},
				{name: "environment value", before: base, after: strings.Replace(base, "FOO=one", "FOO=two", 1), rewrite: true, action: "restart"},
				{name: "directive order", before: base,
					after: strings.Replace(base, "Environment=FOO=one\nEnvironment=BAR=two", "Environment=BAR=two\nEnvironment=FOO=one", 1), rewrite: true, action: "restart"},
				{name: "section", before: base, after: strings.Replace(base, "[Install]", "[Unit]", 1), rewrite: true, action: "restart"},
				{name: "continued value", before: continued, after: strings.Replace(continued, "hello", "goodbye", 1), rewrite: true, action: "restart"},
				{name: "blank ends a continuation", before: continued, after: strings.Replace(continued, "hello", "\nhello", 1), rewrite: true, action: "restart"},
				{name: "trailing space breaks continuation", before: continued, after: strings.Replace(continued, "\\\n", "\\ \n", 1), rewrite: true, action: "restart"},
				{name: "literal comment marker in a value", before: base, after: strings.Replace(base, "FOO=one", `"FOO=one # literal ;"`, 1), rewrite: true, action: "restart"},
				{name: "activation changes", before: base, after: base, action: "stop"},
				{name: "enablement changes", before: base, after: base, action: "disable"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					mode := "0644"
					if tc.modeOnly {
						mode = "0600"
					}
					var command string
					var data []byte
					if manager == "system" {
						current := unitWanted(SystemdUnitArgs{Name: "test", Unit: tc.before})
						wanted := unitWanted(SystemdUnitArgs{Name: "test", Unit: tc.after, Mode: &mode})
						wanted.Started, wanted.Enabled = tc.action != "stop", tc.action != "disable"
						command, data = unitApplyCommand(wanted, &current)
					} else {
						current := userUnitWanted(SystemdUserUnitArgs{User: "sam", Name: "test", Unit: tc.before})
						wanted := userUnitWanted(SystemdUserUnitArgs{User: "sam", Name: "test", Unit: tc.after, Mode: &mode})
						wanted.Started, wanted.Enabled = tc.action != "stop", tc.action != "disable"
						command, data = userUnitApplyCommand(wanted, &current)
					}
					if tc.rewrite && string(data) != tc.after || !tc.rewrite && data != nil {
						t.Errorf("unexpected unit write: %q", data)
					}
					if strings.Contains(command, "daemon-reload") != tc.rewrite {
						t.Errorf("unexpected reload decision: %s", command)
					}
					if tc.modeOnly && !strings.Contains(command, "chmod ") {
						t.Errorf("mode drift needs an in-place chmod: %s", command)
					}
					for _, action := range []string{"restart", "start", "stop", "enable", "disable"} {
						prefix := "systemctl "
						if manager == "user" {
							prefix += "--user "
						}
						if strings.Contains(command, prefix+action+" ") != (tc.action == action) {
							t.Errorf("unexpected %s decision: %s", action, command)
						}
					}
					if tc.action == "" && strings.Contains(command, "systemctl start ") {
						t.Errorf("started a manager for a file-only change: %s", command)
					}
				})
			}
		})
	}
}
