- `SystemdUnit` and `SystemdUserUnit` restart the service again when a comment such as `# rules sha256 <digest>`
  or `# Config SHA-256: <digest>` changes. Since v0.18.1 these counted as cosmetic, so a changed firewall
  rules file or script was written but never loaded. Other comments still restart nothing.
