- **Watchdog** (`watchdogResource` in the Node.js SDK, `WatchdogResource` in the Go SDK): one check and one
  action on one machine, run by a systemd service. The checks are `ports`, `connect`, `http`, `unit` and
  `command`; use `connect` for a Kubernetes hostPort, which is a NAT rule and never a listening socket.
  It acts only after repeated failures, never when the check itself could not run, and waits twice as
  long after every action that did not last, up to `maxCooldownSeconds`. `enabled: false`
  (`Disabled` in Go) switches it off. The machine must already have python3.
