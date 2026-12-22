"use strict";
Object.defineProperty(exports, "__esModule", { value: true });
exports.watchdogResource = exports.watchdogUnit = exports.watchdogConfig = exports.watchdogPaths = void 0;
const node_crypto_1 = require("node:crypto");
const directory_1 = require("../../directory");
const managedFile_1 = require("../../managedFile");
const systemdUnit_1 = require("../../systemdUnit");
const script_1 = require("./script");
/** Where a watchdog's script and config live on the machine. */
function watchdogPaths(name) {
    const directory = `/opt/${name}`;
    return { directory, script: `${directory}/watchdog.py`, config: `${directory}/config.json` };
}
exports.watchdogPaths = watchdogPaths;
/**
 * The watchdog's config, as JSON: the check, the action and the timings, and nothing the runner has
 * to guess. Pure, so the file can be asserted without a machine.
 */
function watchdogConfig(args) {
    const config = { check: args.check };
    if (args.action)
        config.action = args.action;
    if (args.escalate)
        config.escalate = args.escalate;
    for (const key of ['intervalSeconds', 'missesBeforeAction', 'settleSeconds', 'cooldownSeconds', 'maxCooldownSeconds', 'escalateAfter']) {
        if (args[key] !== undefined)
            config[key] = args[key];
    }
    config.log = args.name;
    return JSON.stringify(config, null, 2) + '\n';
}
exports.watchdogConfig = watchdogConfig;
/** The unit: root, this machine's name in the environment, restarted when it dies, and whenever the
 * script or the config changes, because their digest is one of its settings. */
function watchdogUnit(args) {
    var _a, _b, _c;
    const paths = watchdogPaths(args.name);
    const after = ['network-online.target', ...((_a = args.after) !== null && _a !== void 0 ? _a : [])].join(' ');
    return `[Unit]
Description=${(_b = args.description) !== null && _b !== void 0 ? _b : `Watchdog: ${args.name}`}
${args.documentationUrl ? `Documentation=${args.documentationUrl}\n` : ''}After=${after}
Wants=network-online.target

[Service]
Type=simple
Environment=NODE_NAME=${(_c = args.node) !== null && _c !== void 0 ? _c : '%H'}
Environment=WATCHDOG_SHA256=${(0, node_crypto_1.createHash)('sha256').update(script_1.WATCHDOG_SCRIPT + watchdogConfig(args)).digest('hex')}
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
exports.watchdogUnit = watchdogUnit;
/**
 * Install one watchdog on one machine: its directory, the runner, the config and the unit. The machine
 * must have python3; it is not declared here, because removing a declared package purges it, and with it
 * whatever else on the machine runs on Python.
 * Returns what it made, so the caller can order other resources after it.
 */
function watchdogResource(provider, name, args, opts = {}) {
    var _a, _b;
    const paths = watchdogPaths(args.name);
    const directory = new directory_1.Directory(`${name}-dir`, { path: paths.directory, mode: '0755' }, Object.assign(Object.assign({}, opts), { provider }));
    const script = new managedFile_1.ManagedFile(`${name}-script`, {
        path: paths.script, content: script_1.WATCHDOG_SCRIPT, mode: '0755', owner: 'root', group: 'root',
    }, Object.assign(Object.assign({}, opts), { provider, dependsOn: [directory] }));
    const config = new managedFile_1.ManagedFile(`${name}-config`, {
        path: paths.config, content: watchdogConfig(args), mode: '0644', owner: 'root', group: 'root',
    }, Object.assign(Object.assign({}, opts), { provider, dependsOn: [directory] }));
    const unit = new systemdUnit_1.SystemdUnit(`${name}-service`, {
        name: args.name, unit: watchdogUnit(args), enabled: (_a = args.enabled) !== null && _a !== void 0 ? _a : true, started: (_b = args.enabled) !== null && _b !== void 0 ? _b : true,
    }, Object.assign(Object.assign({}, opts), { provider, dependsOn: [script, config] }));
    return [directory, script, config, unit];
}
exports.watchdogResource = watchdogResource;
//# sourceMappingURL=index.js.map