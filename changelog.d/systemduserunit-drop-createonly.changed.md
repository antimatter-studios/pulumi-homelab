- A SystemdUserUnit can now drop `createOnly` in place: turning it from true to false is an in-place
  update that only changes the policy in state when the unit is already as declared (no commands run),
  or settles the unit as a managed one when other inputs changed too. Turning `createOnly` on together
  with a new user or name is still refused.
