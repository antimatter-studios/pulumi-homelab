#!/usr/bin/env python3
"""
watchdog: runs one check, and executes one action when it says the machine is wrong.

Written by pulumi-homelab's watchdog component, which installs this file with a JSON config
beside it. The check and the action are both data — a `kind` and its fields — so a new watchdog is a
config, not a new script, and the same script serves every project that installs it.

    python3 watchdog.py --config /opt/ingress-watchdog/config.json --check
    python3 watchdog.py --config /opt/ingress-watchdog/config.json

Standard library only. It is deliberately small: anything a check needs beyond this belongs in the
check's own action (`run`), where it is visible in the config and in the journal.
"""
import json
import os
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request

DEFAULTS = {
    'intervalSeconds': 60,
    'missesBeforeAction': 2,
    'settleSeconds': 45,
    'cooldownSeconds': 300,
    'maxCooldownSeconds': 3600,
    'escalateAfter': 3,
    'log': 'watchdog',
}


def log(message, name='watchdog'):
    print(f'{name}: {message}', flush=True)


# ---------------------------------------------------------------------------------------------
# The checks. Each takes its config and answers (ok, what to say). Pure tests live beside this file.
# ---------------------------------------------------------------------------------------------


def listening_ports(lines, ports):
    """The ports among `ports` this machine listens on, from /proc/net/tcp and /proc/net/tcp6 lines.

    A line is `sl local_address rem_address st ...`; a listener is state 0A on a wildcard address
    (`00000000:0050` on IPv4, 32 zeroes on IPv6). A socket bound to one address only does not serve
    the machine's own names, so it does not count.

    A Kubernetes hostPort or ServiceLB port is a NAT rule, not a socket: it is never listed here, on a
    healthy node either. Watch those with the `connect` check.
    """
    found = set()
    for line in lines:
        fields = line.split()
        if len(fields) < 4 or fields[0] == 'sl':
            continue
        local, state = fields[1], fields[3]
        if state != '0A' or ':' not in local:
            continue
        address, port_hex = local.rsplit(':', 1)
        if set(address) != {'0'}:
            continue
        try:
            port = int(port_hex, 16)
        except ValueError:
            continue
        if port in ports:
            found.add(port)
    return found


def check_ports(config):
    ports = [int(p) for p in config.get('ports', [])]
    lines = []
    for name in ('/proc/net/tcp', '/proc/net/tcp6'):
        try:
            with open(name, encoding='utf-8') as handle:
                lines.extend(handle.readlines())
        except OSError:
            continue
    missing = sorted(set(ports) - listening_ports(lines, ports))
    if missing:
        return False, 'not listening: ' + ', '.join(str(p) for p in missing)
    return True, 'listening: ' + ', '.join(str(p) for p in ports)


def own_address():
    """The address this machine uses towards the outside. Connecting a UDP socket sends no packet."""
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
        probe.connect(('192.0.2.1', 9))
        return probe.getsockname()[0]


def check_connect(config):
    """Whether a TCP connection opens on every port, on this machine's own address unless `host` is given.

    This follows the same NAT rules a client's connection does, so it sees a hostPort that a list of
    listening sockets cannot.
    """
    host = config.get('host') or own_address()
    timeout = float(config.get('timeoutSeconds', 10))
    failed = []
    for port in config['ports']:
        try:
            socket.create_connection((host, int(port)), timeout=timeout).close()
        except socket.timeout:
            failed.append(f'{port} (no answer)')
        except OSError as failure:
            failed.append(f'{port} ({failure.strerror or failure})')
    if failed:
        return False, 'no connection to: ' + ', '.join(failed)
    return True, 'connects to: ' + ', '.join(str(p) for p in config['ports'])


def check_http(config):
    url = config['url']
    expect = int(config.get('expect', 200))
    timeout = float(config.get('timeoutSeconds', 15))
    request = urllib.request.Request(url, method='GET', headers={'User-Agent': 'pulumi-homelab-watchdog'})
    try:
        with urllib.request.urlopen(request, timeout=timeout) as answer:
            code = answer.status
    except urllib.error.HTTPError as failure:
        code = failure.code
    except (urllib.error.URLError, OSError, ValueError) as failure:
        return False, f'{url} did not answer: {failure}'
    if code != expect:
        return False, f'{url} answered {code}, not {expect}'
    return True, f'{url} answered {code}'


def check_unit(config):
    unit = config['unit']
    active = subprocess.run(['systemctl', 'is-active', '--quiet', unit], capture_output=True).returncode == 0
    return (True, f'{unit} is active') if active else (False, f'{unit} is not active')


def check_command(config):
    """A check written as a command: exit status 0 is healthy, anything else is the fault."""
    argv = [str(a) for a in config['argv']]
    timeout = float(config.get('timeoutSeconds', 60))
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return False, f'{argv[0]} did not finish in {timeout:g} s'
    said = (done.stdout or done.stderr or '').strip().splitlines()
    return done.returncode == 0, (said[0][:200] if said else f'{argv[0]} exited {done.returncode}')


CHECKS = {'ports': check_ports, 'connect': check_connect, 'http': check_http, 'unit': check_unit,
          'command': check_command}


def run_check(check):
    """(True, False or None, what to say). None: the check itself could not run, which says nothing
    about the machine, so no action may follow from it."""
    try:
        return CHECKS[check['kind']](check)
    except Exception as failure:  # whatever it is, it must not end the watchdog or start an action
        return None, f'the check could not run: {failure!r}'


# ---------------------------------------------------------------------------------------------
# The actions. An action runs only when the check has failed enough times to be believed, and its
# command is printed before it runs, so the journal says exactly what was done.
# ---------------------------------------------------------------------------------------------


def action_command(action, node):
    """The argv an action runs, from its kind. Nothing is built from an untrusted string."""
    kind = action['kind']
    if kind == 'deletePods':
        argv = ['k3s', 'kubectl', '-n', action.get('namespace', 'default'), 'delete', 'pod']
        if action.get('label'):
            argv += ['-l', action['label']]
        if action.get('thisNode'):
            argv += ['--field-selector', f'spec.nodeName={node}']
        if action.get('name'):
            argv += [action['name']]
        return argv
    if kind == 'restartUnit':
        return ['systemctl', 'restart', action['unit']]
    if kind == 'run':
        return [str(a) for a in action['argv']]
    raise SystemExit(f'watchdog: unknown action kind {kind!r}')


def run_command(argv, name, timeout=180):
    log('running: ' + ' '.join(argv), name)
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=timeout)
    except (OSError, subprocess.TimeoutExpired) as failure:
        log(f'  did not finish: {failure}', name)
        return 1
    for line in (done.stdout or '').splitlines() + (done.stderr or '').splitlines():
        log('  ' + line, name)
    return done.returncode


# ---------------------------------------------------------------------------------------------
# The decision: believe only repeated failures, and wait twice as long after every action that did
# not last, so a repair that does not help is never a loop.
# ---------------------------------------------------------------------------------------------


def cooldown_after(actions_taken, cooldown, max_cooldown):
    """The wait after the nth action in a row: cooldown, then double each time, up to max_cooldown."""
    return min(cooldown * 2 ** min(max(actions_taken - 1, 0), 30), max(cooldown, max_cooldown))


def should_act(failures, cooldown_left, actions_taken, escalate_after, misses_before_action, can_escalate=True):
    """'none', 'act' or 'escalate' — the whole decision, so it can be tested without a machine."""
    if cooldown_left > 0 or failures < misses_before_action:
        return 'none'
    return 'escalate' if can_escalate and actions_taken >= escalate_after else 'act'


class Decider:
    """What the watchdog remembers between checks. Times are passed in, so tests need no clock."""

    def __init__(self, settings, can_escalate):
        self.settings, self.can_escalate = settings, can_escalate
        self.failures = self.actions_taken = 0
        self.cooldown = self.cooldown_until = 0.0
        self.healthy_since = None

    def healthy(self, now):
        """A repair counts as having helped only once it has held for as long as the last cooldown.
        Until then the back-off stands, so a fault that keeps returning is not repaired in a loop."""
        self.failures = 0
        if self.healthy_since is None:
            self.healthy_since = now
        if self.actions_taken and now - self.healthy_since >= self.cooldown:
            self.actions_taken = 0

    def failed(self, now):
        self.healthy_since = None
        self.failures += 1
        return should_act(self.failures, self.cooldown_until - now, self.actions_taken,
                          self.settings['escalateAfter'], self.settings['missesBeforeAction'], self.can_escalate)

    def acted(self, now):
        self.actions_taken += 1
        self.cooldown = cooldown_after(self.actions_taken, self.settings['cooldownSeconds'],
                                       self.settings['maxCooldownSeconds'])
        self.cooldown_until = now + self.cooldown


def main(argv=None):
    arguments = sys.argv[1:] if argv is None else list(argv)
    config_path = None
    once = False
    index = 0
    while index < len(arguments):
        if arguments[index] == '--config':
            config_path = arguments[index + 1]
            index += 2
        elif arguments[index] == '--check':
            once = True
            index += 1
        else:
            raise SystemExit(f'watchdog: unknown argument {arguments[index]!r}')
    if not config_path:
        raise SystemExit('watchdog: --config is required')

    with open(config_path, encoding='utf-8') as handle:
        config = json.load(handle)
    settings = {**DEFAULTS, **{k: v for k, v in config.items() if k in DEFAULTS}}
    name, node = settings['log'], os.environ.get('NODE_NAME') or socket.gethostname()
    check, action = config['check'], config.get('action')
    escalation = config.get('escalate')

    if check['kind'] not in CHECKS:
        raise SystemExit(f'watchdog: unknown check kind {check["kind"]!r}')

    if once:
        ok, said = run_check(check)
        log(f'{node}: {said}', name)
        return 0 if ok else 1

    log(f'{node}: watching {check["kind"]}', name)
    decider = Decider(settings, bool(escalation))
    while True:
        ok, said = run_check(check)
        if ok:
            if decider.failures:
                log(f'{node}: healthy again — {said}', name)
            decider.healthy(time.monotonic())
        elif ok is None:
            log(f'{node}: {said}; doing nothing', name)
        else:
            step = decider.failed(time.monotonic())
            log(f'{node}: {said} (failure {decider.failures})', name)
            if step != 'none' and not action:
                log(f'{node}: the check failed and the config names no action', name)
            elif step != 'none':
                if step == 'escalate':
                    log(f'{node}: {decider.actions_taken} actions did not help: escalating', name)
                code = run_command(action_command(escalation if step == 'escalate' else action, node), name)
                decider.acted(time.monotonic())
                log(f'{node}: action {decider.actions_taken} exited {code}; '
                    f'no other action for {decider.cooldown:g} s', name)
                time.sleep(settings['settleSeconds'])
                continue
        time.sleep(settings['intervalSeconds'])


if __name__ == '__main__':
    raise SystemExit(main())
