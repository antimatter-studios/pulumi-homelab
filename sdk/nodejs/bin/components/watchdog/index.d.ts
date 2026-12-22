import * as pulumi from '@pulumi/pulumi';
import type { Provider } from '../../provider';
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
{
    kind: 'ports';
    ports: number[];
}
/** A URL that must answer with this status (200 unless given). */
 | {
    kind: 'http';
    url: string;
    expect?: number;
    timeoutSeconds?: number;
}
/** A systemd unit (system) that must be active. */
 | {
    kind: 'unit';
    unit: string;
}
/** Any command whose exit status is the answer: 0 healthy, anything else the fault. */
 | {
    kind: 'command';
    argv: string[];
    timeoutSeconds?: number;
};
/** What a watchdog does when the check says the machine is wrong. Its argv is printed first. */
export type WatchdogAction = 
/** Delete pods by label and/or name; `thisNode` adds `--field-selector spec.nodeName=$NODE_NAME`. */
{
    kind: 'deletePods';
    namespace?: string;
    label?: string;
    name?: string;
    thisNode?: boolean;
}
/** `systemctl restart <unit>`. */
 | {
    kind: 'restartUnit';
    unit: string;
}
/** Any argv. The project owns what it means. */
 | {
    kind: 'run';
    argv: string[];
};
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
export declare function watchdogPaths(name: string): {
    directory: string;
    script: string;
    config: string;
};
/**
 * The watchdog's config, as JSON: the check, the action and the timings, and nothing the runner has
 * to guess. Pure, so the file can be asserted without a machine.
 */
export declare function watchdogConfig(args: WatchdogArgs): string;
/** The unit: root, this machine's name in the environment, restarted when it dies. */
export declare function watchdogUnit(args: WatchdogArgs): string;
/**
 * Install one watchdog on one machine: python3, its directory, the runner, the config and the unit.
 * Returns what it made, so the caller can order other resources after it.
 */
export declare function watchdogResource(provider: Provider, name: string, args: WatchdogArgs, opts?: pulumi.CustomResourceOptions): pulumi.Resource[];
