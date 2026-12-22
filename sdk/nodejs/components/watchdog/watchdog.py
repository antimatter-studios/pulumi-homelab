#!/usr/bin/env python3
"""
watchdog: runs one check, and executes one action when it says the machine is wrong.

Written by pulumi-homelab's `src/watchdog/index.ts`, which installs this file with a JSON config
beside it. The check and the action are both data — a `kind` and its fields — so a new watchdog is a
config, not a new script, and the same script serves every project that installs it.

    python3 watchdog.py --config /opt/ingress-watchdog/config.json --check
    python3 watchdog.py --config /opt/ingress-watchdog/config.json

Standard library only. It is deliberately small: anything a check needs beyond this belongs in the
check's own action (`run`), where it is visible in the config and in the journal.
"""
import json
import os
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
    done = subprocess.run(argv, capture_output=True, text=True, timeout=float(config.get('timeoutSeconds', 60)))
    said = (done.stdout or done.stderr or '').strip().splitlines()
    return done.returncode == 0, (said[0][:200] if said else f'{argv[0]} exited {done.returncode}')


CHECKS = {'ports': check_ports, 'http': check_http, 'unit': check_unit, 'command': check_command}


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
# The loop: believe a failure twice, wait between actions, escalate when the action keeps failing.
# ---------------------------------------------------------------------------------------------


def should_act(failures, cooldown_left, actions_taken, escalate_after, misses_before_action):
    """'none', 'act' or 'escalate' — the whole decision, so it can be tested without a machine."""
    if cooldown_left > 0 or failures < misses_before_action:
        return 'none'
    return 'escalate' if actions_taken >= escalate_after else 'act'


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
    name, node = settings['log'], os.environ.get('NODE_NAME', '')
    check, action = config['check'], config.get('action')
    escalation = config.get('escalate')

    if check['kind'] not in CHECKS:
        raise SystemExit(f'watchdog: unknown check kind {check["kind"]!r}')

    if once:
        ok, said = CHECKS[check['kind']](check)
        log(f'{node}: {said}', name)
        return 0 if ok else 1

    log(f'{node}: watching {check["kind"]}', name)
    failures = actions_taken = 0
    cooldown_until = 0.0
    while True:
        ok, said = CHECKS[check['kind']](check)
        if ok:
            if failures:
                log(f'{node}: healthy again — {said}', name)
            failures = actions_taken = 0
            time.sleep(settings['intervalSeconds'])
            continue

        failures += 1
        log(f'{node}: {said} (failure {failures})', name)
        step = should_act(failures, cooldown_until - time.time(), actions_taken,
                          settings['escalateAfter'], settings['missesBeforeAction'])
        if step == 'none':
            time.sleep(settings['intervalSeconds'])
            continue
        if step == 'act':
            if not action:
                log(f'{node}: the check failed and the config names no action', name)
                time.sleep(settings['intervalSeconds'])
                continue
            run_command(action_command(action, node), name)
            actions_taken += 1
        elif escalation:
            log(f'{node}: the action did not help {actions_taken} times: escalating', name)
            run_command(action_command(escalation, node), name)
            actions_taken = 0
        else:
            log(f'{node}: the action did not help and the config names no escalation', name)
            time.sleep(settings['intervalSeconds'])
            continue

        cooldown_until = time.time() + settings['cooldownSeconds']
        time.sleep(settings['settleSeconds'])
        settled, said = CHECKS[check['kind']](check)
        if settled:
            log(f'{node}: repaired — {said}', name)
            failures = actions_taken = 0


if __name__ == '__main__':
    raise SystemExit(main())
