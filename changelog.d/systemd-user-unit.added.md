- **`SystemdUserUnit`** — a service that belongs to an account. Its file is in the account's own
  `~/.config/systemd/user`, the account's own systemd runs it, and lingering is turned on so that it
  runs from boot with nobody logged in. Everything in the home is read and written as the account,
  never as root. A missing file, lingering turned off, and a stopped or disabled unit are all drift.
  A missing final newline is added. Delete stops and disables the unit and removes its file only if
  the bytes still match the provider's last write. Lingering stays on. The id is `user/name`.
- **Go `T3CodeResource`** — `Unit.UserUnit` declares the service as a `SystemdUserUnit` instead of a system
  service; `Unit.RequiresMount` names a mount point it follows, starting and stopping with it; and
  `Unit.RequiresFile` names a file that must exist before it starts; until it does, the
  service fails and is tried again.
- **Go `T3CodeResource`** — `User` installs T3 Code on an account that is declared elsewhere. For
  that account, `Git.Config` supplies the content of `~/.gitconfig`, `Git.KeyFile` selects a key to
  manage, and `Agents` selects which agent CLIs to install. Each is opt-in. `Unit.Limits` takes
  `MemoryLow` and the `ManagedOOM` settings.
