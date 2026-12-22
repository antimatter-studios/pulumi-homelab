package homelab

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// A watchdog: one check and one action, on one machine.
//
// The check and the action are data. The script (WatchdogScript, generated from the Node.js component's
// watchdog.py) knows a few kinds of each, so a watchdog is a config rather than a script: the same runner
// serves a machine's web ports, a URL that stopped answering, a unit that died, and whatever a project
// needs next. A project says what to watch and what to do about it; this helper installs and runs it.
//
// 2026-12-22: every public name in antimatter-vps went dark while all four nodes were Ready and Traefik
// was healthy, because ServiceLB's hostPorts answered on no node; deleting the
// `svclb-traefik-*` pods brought them back at once. That is the action an estate gives the ingress
// watchdog (kind deletePods, thisNode true).

// WatchdogCheck is what a watchdog looks at. The runner has one function per kind.
type WatchdogCheck struct {
	// Kind is "ports" (wildcard TCP listeners), "connect" (a TCP connection to each port, the check for a
	// Kubernetes hostPort, which is a NAT rule and never a listening socket), "http" (a URL and its status), "unit" (systemd active)
	// or "command" (exit status 0 is healthy).
	Kind  string `json:"kind"`
	Ports []int  `json:"ports,omitempty"`
	// Host is where "connect" connects: the machine's own address unless given.
	Host           string   `json:"host,omitempty"`
	URL            string   `json:"url,omitempty"`
	Expect         *int     `json:"expect,omitempty"`
	TimeoutSeconds *float64 `json:"timeoutSeconds,omitempty"`
	Unit           string   `json:"unit,omitempty"`
	Argv           []string `json:"argv,omitempty"`
}

// WatchdogAction is what a watchdog does when the check says the machine is wrong. Its argv is printed
// before it runs, so the journal is the record.
type WatchdogAction struct {
	// Kind is "deletePods" (namespace, label, name, thisNode), "restartUnit" (unit) or "run" (argv).
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace,omitempty"`
	Label     string   `json:"label,omitempty"`
	Name      string   `json:"name,omitempty"`
	ThisNode  bool     `json:"thisNode,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	Argv      []string `json:"argv,omitempty"`
}

// WatchdogArgs is one watchdog on one machine.
type WatchdogArgs struct {
	// Name is the unit and its directory: `ingress-watchdog` → /opt/ingress-watchdog/ and ingress-watchdog.service.
	Name  string        `json:"name"`
	Check WatchdogCheck `json:"check"`
	// Action is what to do about it. Nil only where the check alone is the point.
	Action *WatchdogAction `json:"action,omitempty"`
	// Escalate is the heavier step after EscalateAfter actions that did not help.
	Escalate           *WatchdogAction `json:"escalate,omitempty"`
	IntervalSeconds    *int            `json:"intervalSeconds,omitempty"`
	MissesBeforeAction *int            `json:"missesBeforeAction,omitempty"`
	SettleSeconds      *int            `json:"settleSeconds,omitempty"`
	// CooldownSeconds is the wait after an action. It doubles for every action that did not last, up to
	// MaxCooldownSeconds (an hour unless given), so a repair that does not help is never a loop.
	CooldownSeconds    *int `json:"cooldownSeconds,omitempty"`
	MaxCooldownSeconds *int `json:"maxCooldownSeconds,omitempty"`
	EscalateAfter      *int `json:"escalateAfter,omitempty"`
	// Disabled is the off switch: everything stays installed, with the unit stopped and disabled.
	Disabled bool `json:"-"`
	// Node is the machine's name as the cluster knows it, for ThisNode. Its hostname unless given.
	Node string `json:"-"`
	// After is the units this must come up after: what it watches, usually.
	After []string `json:"-"`
	// Description is one line for Description=.
	Description string `json:"-"`
	// DocumentationURL is a page for Documentation=.
	DocumentationURL string `json:"-"`
}

// WatchdogPaths is where a watchdog's script and config live on the machine.
func WatchdogPaths(name string) (directory, script, config string) {
	directory = "/opt/" + name
	return directory, directory + "/watchdog.py", directory + "/config.json"
}

// WatchdogConfig is the watchdog's config as JSON: the check, the action and the timings, and nothing the
// runner has to guess. Pure, so the file can be asserted without a machine.
func WatchdogConfig(args *WatchdogArgs) (string, error) {
	if args == nil || strings.TrimSpace(args.Name) == "" {
		return "", errors.New("watchdog: a name is required")
	}
	if strings.TrimSpace(args.Check.Kind) == "" {
		return "", errors.New("watchdog: a check kind is required")
	}
	config := struct {
		Check              WatchdogCheck   `json:"check"`
		Action             *WatchdogAction `json:"action,omitempty"`
		Escalate           *WatchdogAction `json:"escalate,omitempty"`
		IntervalSeconds    *int            `json:"intervalSeconds,omitempty"`
		MissesBeforeAction *int            `json:"missesBeforeAction,omitempty"`
		SettleSeconds      *int            `json:"settleSeconds,omitempty"`
		CooldownSeconds    *int            `json:"cooldownSeconds,omitempty"`
		MaxCooldownSeconds *int            `json:"maxCooldownSeconds,omitempty"`
		EscalateAfter      *int            `json:"escalateAfter,omitempty"`
		Log                string          `json:"log"`
	}{args.Check, args.Action, args.Escalate, args.IntervalSeconds, args.MissesBeforeAction,
		args.SettleSeconds, args.CooldownSeconds, args.MaxCooldownSeconds, args.EscalateAfter, args.Name}
	body, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body) + "\n", nil
}

// WatchdogUnit is the unit: root, the machine's name in the environment, restarted when it dies, and
// whenever the script or the config changes, because their digest is one of its settings.
func WatchdogUnit(args *WatchdogArgs) (string, error) {
	if args == nil || strings.TrimSpace(args.Name) == "" {
		return "", errors.New("watchdog: a name is required")
	}
	configText, err := WatchdogConfig(args)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(WatchdogScript + configText))
	node := args.Node
	if node == "" {
		node = "%H"
	}
	_, script, config := WatchdogPaths(args.Name)
	after := append([]string{"network-online.target"}, args.After...)
	description := args.Description
	if description == "" {
		description = "Watchdog: " + args.Name
	}
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", description)
	if args.DocumentationURL != "" {
		fmt.Fprintf(&b, "Documentation=%s\n", args.DocumentationURL)
	}
	fmt.Fprintf(&b, "After=%s\n", strings.Join(after, " "))
	b.WriteString("Wants=network-online.target\n\n[Service]\n")
	fmt.Fprintf(&b, "Type=simple\nEnvironment=NODE_NAME=%s\nEnvironment=WATCHDOG_SHA256=%s\n", node, hex.EncodeToString(digest[:]))
	fmt.Fprintf(&b, "ExecStart=/usr/bin/python3 %s --config %s\n", script, config)
	b.WriteString("Restart=always\nRestartSec=10\nStandardOutput=journal\nStandardError=journal\nPrivateTmp=yes\n\n")
	b.WriteString("[Install]\nWantedBy=multi-user.target\n")
	return b.String(), nil
}

// WatchdogResource installs one watchdog on one machine: its directory, the runner, the config and the unit,
// which it returns. The machine must have python3; it is not declared here, because removing a declared
// package purges it, and with it whatever else on the machine runs on Python.
func WatchdogResource(ctx *pulumi.Context, provider *Provider, name string, args *WatchdogArgs, opts ...pulumi.ResourceOption) (pulumi.Resource, error) {
	if args == nil {
		return nil, errors.New("watchdog: args is required")
	}
	configText, err := WatchdogConfig(args)
	if err != nil {
		return nil, err
	}
	unitText, err := WatchdogUnit(args)
	if err != nil {
		return nil, err
	}
	directory, scriptPath, configPath := WatchdogPaths(args.Name)
	base := slices.Clone(opts)
	if provider != nil {
		base = append(base, pulumi.Provider(provider))
	}
	dir, err := NewDirectory(ctx, name+"-dir", &DirectoryArgs{Path: pulumi.String(directory), Mode: pulumi.StringPtr("0755")}, base...)
	if err != nil {
		return nil, err
	}
	fileOpts := append(slices.Clone(base), pulumi.DependsOn([]pulumi.Resource{dir}))
	script, err := NewManagedFile(ctx, name+"-script", &ManagedFileArgs{
		Path: pulumi.String(scriptPath), Content: pulumi.String(WatchdogScript), Mode: pulumi.StringPtr("0755"),
		Owner: pulumi.StringPtr("root"), Group: pulumi.StringPtr("root"),
	}, fileOpts...)
	if err != nil {
		return nil, err
	}
	config, err := NewManagedFile(ctx, name+"-config", &ManagedFileArgs{
		Path: pulumi.String(configPath), Content: pulumi.String(configText), Mode: pulumi.StringPtr("0644"),
		Owner: pulumi.StringPtr("root"), Group: pulumi.StringPtr("root"),
	}, fileOpts...)
	if err != nil {
		return nil, err
	}
	unit, err := NewSystemdUnit(ctx, name+"-service", &SystemdUnitArgs{
		Name: pulumi.String(args.Name), Unit: pulumi.String(unitText), Enabled: pulumi.Bool(!args.Disabled), Started: pulumi.Bool(!args.Disabled),
	}, append(slices.Clone(base), pulumi.DependsOn([]pulumi.Resource{script, config}))...)
	if err != nil {
		return nil, err
	}
	return unit, nil
}
