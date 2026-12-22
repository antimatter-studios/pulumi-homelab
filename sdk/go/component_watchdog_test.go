package homelab

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWatchdogConfigIsTheDataTheRunnerReads(t *testing.T) {
	limit := 30
	args := &WatchdogArgs{
		Name:  "ingress-watchdog",
		Check: WatchdogCheck{Kind: "connect", Ports: []int{80, 443, 2222}},
		Action: &WatchdogAction{Kind: "deletePods", Namespace: "kube-system",
			Label: "svccontroller.k3s.cattle.io/svcname=traefik", ThisNode: true},
		Escalate:         &WatchdogAction{Kind: "restartUnit", Unit: "k3s-agent"},
		IntervalSeconds:  &limit,
		After:            []string{"k3s-agent.service"},
		Description:      "Ingress watchdog: the entrypoints, kept listening",
		DocumentationURL: "https://example.invalid/watchdog",
	}
	text, err := WatchdogConfig(args)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	equal(t, got["log"], "ingress-watchdog")
	check := got["check"].(map[string]any)
	equal(t, check["kind"], "connect")
	deepEqual(t, check["ports"], []any{float64(80), float64(443), float64(2222)})
	action := got["action"].(map[string]any)
	equal(t, action["kind"], "deletePods")
	deepEqual(t, action["thisNode"], true)
	deepEqual(t, got["intervalSeconds"], float64(30))
	if _, ok := got["description"]; ok {
		t.Error("the description is not runner config")
	}
	// No timings invented, no action invented for a check with none.
	bare := &WatchdogArgs{Name: "n", Check: WatchdogCheck{Kind: "http", URL: "https://example.invalid/"}}
	bareText, err := WatchdogConfig(bare)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"intervalSeconds", "\"action\"", "escalate"} {
		if strings.Contains(bareText, absent) {
			t.Errorf("bare config should not name %s: %s", absent, bareText)
		}
	}
}

func TestWatchdogUnitAndPaths(t *testing.T) {
	args := &WatchdogArgs{Name: "ingress-watchdog", Check: WatchdogCheck{Kind: "ports", Ports: []int{80}},
		After: []string{"k3s-agent.service"}, Description: "Ingress watchdog", DocumentationURL: "https://example.invalid/w"}
	unit, err := WatchdogUnit(args)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Description=Ingress watchdog\n",
		"Documentation=https://example.invalid/w\n",
		"After=network-online.target k3s-agent.service\n",
		"Environment=NODE_NAME=%H\n",
		"ExecStart=/usr/bin/python3 /opt/ingress-watchdog/watchdog.py --config /opt/ingress-watchdog/config.json\n",
		"Restart=always\n",
		"WantedBy=multi-user.target\n",
	} {
		contains(t, unit, want)
	}
	// systemd restarts the service only for a changed setting, so a changed config must change one.
	args.Check.Ports = []int{80, 443}
	args.Node = "s2"
	changed, err := WatchdogUnit(args)
	if err != nil {
		t.Fatal(err)
	}
	digestLine := func(unit string) string {
		_, rest, _ := strings.Cut(unit, "Environment=WATCHDOG_SHA256=")
		digest, _, _ := strings.Cut(rest, "\n")
		return digest
	}
	if len(digestLine(unit)) != 64 || digestLine(unit) == digestLine(changed) {
		t.Errorf("a changed config must change the unit: %q, %q", digestLine(unit), digestLine(changed))
	}
	contains(t, changed, "Environment=NODE_NAME=s2\n")
	dir, script, config := WatchdogPaths("ingress-watchdog")
	equal(t, dir, "/opt/ingress-watchdog")
	equal(t, script, "/opt/ingress-watchdog/watchdog.py")
	equal(t, config, "/opt/ingress-watchdog/config.json")
	if _, err := WatchdogUnit(&WatchdogArgs{}); err == nil {
		t.Error("a watchdog without a name is refused")
	}
}

func TestWatchdogScriptIsTheRunnersOwn(t *testing.T) {
	// The Go constant is generated from the Node.js component's watchdog.py by scripts/gen-sdk.sh.
	if !strings.Contains(WatchdogScript, "def main(") || len(WatchdogScript) < 1000 {
		t.Fatal("WatchdogScript is not the runner")
	}
	for _, kind := range []string{"'ports': check_ports", "'connect': check_connect", "'http': check_http", "'unit': check_unit", "'command': check_command"} {
		contains(t, WatchdogScript, kind)
	}
	for _, kind := range []string{"deletePods", "restartUnit", "run"} {
		contains(t, WatchdogScript, kind)
	}
	if strings.Contains(WatchdogScript, "shell=True") {
		t.Error("the runner never uses a shell")
	}
}
