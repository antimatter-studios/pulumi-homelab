- A SystemdUserUnit can now drop `createOnly` in place: turning it from true to false is an in-place
  update that only changes the policy in state when the unit is already as declared (only a read of the
  unit runs), or settles the unit as a managed one when other inputs changed too. A create-only unit has
  no written digest; the transition adopts the digest of the unit in state when the file still holds it,
  so a later rename or delete removes the old file. A file edited outside Pulumi gets no digest and is
  still left in place with a warning. Turning `createOnly` on together with a new user or name is still
  refused.
