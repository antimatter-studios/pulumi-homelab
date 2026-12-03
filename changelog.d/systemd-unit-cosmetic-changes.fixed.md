- `SystemdUnit` and `SystemdUserUnit` apply cosmetic unit-file edits and mode changes without
  restarting the service. Changed directives, including reordered assignments, still trigger
  a restart for services declared to be running.
