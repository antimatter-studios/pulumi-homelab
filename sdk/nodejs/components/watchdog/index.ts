import * as pulumi from '@pulumi/pulumi';
import { AptPackages } from '../../aptPackages';
import { Directory } from '../../directory';
import { ManagedFile } from '../../managedFile';
import { SystemdUnit } from '../../systemdUnit';
import type { Provider } from '../../provider';
import { WATCHDOG_SCRIPT } from './script';

/**
 * A watchdog: one check and one action, on one machine.
 *
 * The check and the action are data. `watchdog.py` (installed beside the config) knows a few kinds of
 * each, so a watchdog is a config rather than a script: the same runner serves a machine's web ports, a
 * URL that stopped answering, a unit that died, and whatever a project needs next. A project says
 * *what* to watch and *what to do about it*; this component says how to install and run it.
 *
 * It is deliberately small and local:
 *
 * - one machine, never a cluster: a check must not repair somebody else's machine from here;
 * - a failure is believed only after `missesBeforeAction` in a row, so an upgrade is never fought;
 * - the action runs at most once per `cooldownSeconds`, and after `escalateAfter` actions that did not
 *   help, the `escalate` action runs instead — the escalation is opt-in, never a quiet second repair;
 * - every action is printed with its argv before it runs, so the journal is the record.
 *
 * 2026-12-22: every public name in antimatter-vps went dark while all four nodes were Ready and
 * Traefik was healthy, because ServiceLB's hostPorts were not listening on any node. Deleting the
 * `svclb-traefik-*` pods brought them back at once, so that is the action a project gives this
 * component: `{ kind: 'deletePods', namespace: 'kube-system', label: '...svcname=traefik', thisNode: true }`.
 */

/** What a watchdog looks at. The runner has one function per kind. */
export type WatchdogCheck =
    /** Wildcard listeners on these TCP ports, from /proc/net/tcp{,6} — the kernel's own answer. */
    | { kind: 'ports'; ports: number[] }
    /** A URL that must answer with this status (200 unless given). */
    | { kind: 'http'; url: string; expect?: number; timeoutSeconds?: number }
    /** A systemd unit (system) that must be active. */
    | { kind: 'unit'; unit: string }
    /** Any command whose exit status is the answer: 0 healthy, anything else the fault. */
    | { kind: 'command'; argv: string[]; timeoutSeconds?: number };

/** What a watchdog does when the check says the machine is wrong. Its argv is printed first. */
export type WatchdogAction =
    /** Delete pods by label and/or name; `thisNode` adds `--field-selector spec.nodeName=$NODE_NAME`. */
    | { kind: 'deletePods'; namespace?: string; label?: string; name?: string; thisNode?: boolean }
    /** `systemctl restart <unit>`. */
    | { kind: 'restartUnit'; unit: string }
    /** Any argv. The project owns what it means. */
    | { kind: 'run'; argv: string[] };

export interface WatchdogArgs {
    /** The unit and its directory: `ingress-watchdog` → `/opt/ingress-watchdog/` and `ingress-watchdog.service`. */
    name: string;
    check: WatchdogCheck;
    /** What to do about it. Omitted only where the check alone is the point (no repair). */
    action?: WatchdogAction;
    /** The heavier step, when `action` has not helped `escalateAfter` times. */
    escalate?: WatchdogAction;
    intervalSeconds?: number;
    missesBeforeAction?: number;
    settleSeconds?: number;
    cooldownSeconds?: number;
    escalateAfter?: number;
    /** The units this must come up after: what it watches, usually. */
    after?: string[];
    /** One line for `Description=`. */
    description?: string;
    /** A page for `Documentation=`, when the project has one. */
    documentationUrl?: string;
}

/** Where a watchdog's script and config live on the machine. */
export function watchdogPaths(name: string): { directory: string; script: string; config: string } {
    const directory = `/opt/${name}`;
    return { directory, script: `${directory}/watchdog.py`, config: `${directory}/config.json` };
}

/**
 * The watchdog's config, as JSON: the check, the action and the timings, and nothing the runner has
 * to guess. Pure, so the file can be asserted without a machine.
 */
export function watchdogConfig(args: WatchdogArgs): string {
    const config: Record<string, unknown> = { check: args.check };
    if (args.action) config.action = args.action;
    if (args.escalate) config.escalate = args.escalate;
    for (const key of ['intervalSeconds', 'missesBeforeAction', 'settleSeconds', 'cooldownSeconds', 'escalateAfter'] as const) {
        if (args[key] !== undefined) config[key] = args[key];
    }
    config.log = args.name;
    return JSON.stringify(config, null, 2) + '\n';
}

/** The unit: root, this machine's name in the environment, restarted when it dies. */
export function watchdogUnit(args: WatchdogArgs): string {
    const paths = watchdogPaths(args.name);
    const after = ['network-online.target', ...(args.after ?? [])].join(' ');
    return `[Unit]
Description=${args.description ?? `Watchdog: ${args.name}`}
${args.documentationUrl ? `Documentation=${args.documentationUrl}\n` : ''}After=${after}
Wants=network-online.target

[Service]
Type=simple
Environment=NODE_NAME=%H
ExecStart=/usr/bin/python3 ${paths.script} --config ${paths.config}
Restart=always
RestartSec=10
StandardOutput=journal
StandardError=journal
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
`;
}

/**
 * Install one watchdog on one machine: python3, its directory, the runner, the config and the unit.
 * Returns what it made, so the caller can order other resources after it.
 */
export function watchdogResource(
    provider: Provider,
    name: string,
    args: WatchdogArgs,
    opts: pulumi.CustomResourceOptions = {},
): pulumi.Resource[] {
    const paths = watchdogPaths(args.name);

    const packages = new AptPackages(`${name}-packages`, { names: ['python3'] }, { ...opts, provider });
    const directory = new Directory(`${name}-dir`, { path: paths.directory, mode: '0755' }, { ...opts, provider });
    const script = new ManagedFile(`${name}-script`, {
        path: paths.script, content: WATCHDOG_SCRIPT, mode: '0755', owner: 'root', group: 'root',
    }, { ...opts, provider, dependsOn: [directory] });
    const config = new ManagedFile(`${name}-config`, {
        path: paths.config, content: watchdogConfig(args), mode: '0644', owner: 'root', group: 'root',
    }, { ...opts, provider, dependsOn: [directory] });
    const unit = new SystemdUnit(`${name}-service`, {
        name: args.name, unit: watchdogUnit(args), enabled: true, started: true,
    }, { ...opts, provider, dependsOn: [packages, script, config] });

    return [packages, directory, script, config, unit];
}
