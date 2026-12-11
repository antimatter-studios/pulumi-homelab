package homelab

import (
	"context"
	"fmt"
	"strings"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/antimatter-studios/pulumi-homelab/provider/jscompat"
	"github.com/antimatter-studios/pulumi-homelab/provider/mode"
	"github.com/antimatter-studios/pulumi-homelab/provider/systemd"
)

// SystemdUserUnit is a service that belongs to an account: its file is in the account's own
// ~/.config/systemd/user, the account's own systemd runs it, and lingering keeps that systemd
// running from boot with nobody logged in.
type SystemdUserUnit struct{}

// SystemdUserUnitArgs are the inputs of a SystemdUserUnit.
type SystemdUserUnitArgs struct {
	CreateOnly *bool   `pulumi:"createOnly,optional"`
	User       string  `pulumi:"user"`
	Name       string  `pulumi:"name"`
	Unit       string  `pulumi:"unit"`
	Enabled    *bool   `pulumi:"enabled,optional"`
	Started    *bool   `pulumi:"started,optional"`
	Mode       *string `pulumi:"mode,optional"`
}

// SystemdUserUnitState is what is kept in state.
type SystemdUserUnitState struct {
	CreateOnly    *bool   `pulumi:"createOnly,optional"`
	User          string  `pulumi:"user"`
	Name          string  `pulumi:"name"`
	Unit          string  `pulumi:"unit"`
	Enabled       bool    `pulumi:"enabled"`
	Started       bool    `pulumi:"started"`
	Mode          string  `pulumi:"mode"`
	Path          string  `pulumi:"path"`
	Linger        bool    `pulumi:"linger"`
	UnitFileState string  `pulumi:"unitFileState"`
	WrittenDigest *string `pulumi:"writtenDigest,optional"`
}

func (a *SystemdUserUnitArgs) Annotate(an infer.Annotator) {
	an.Describe(&a.CreateOnly, "Preserve an existing entry and leave it in place on deletion. Defaults to false.")
	an.Describe(&a.User, "The account the service belongs to and runs as.")
	an.Describe(&a.Name, "The unit's name, without .service.")
	an.Describe(&a.Unit, "The unit file's content. A missing final newline is added. User= and Group= do not belong in it.")
	an.Describe(&a.Enabled, "Whether it starts at boot. On by default.")
	an.Describe(&a.Started, "Whether it is running now. On by default.")
	an.Describe(&a.Mode, "The unit file's mode, 0644 by default.")
}

func (s *SystemdUserUnitState) Annotate(an infer.Annotator) {
	an.Describe(&s.Path, "Where the unit file is, in the account's home.")
	an.Describe(&s.Linger, "Whether the account's systemd runs without a login.")
	an.Describe(&s.UnitFileState, "What systemctl --user show says the unit file state is.")
	an.Describe(&s.WrittenDigest, "SHA-256 of the bytes last written by the provider, used to guard deletion.")
}

func (r *SystemdUserUnit) Annotate(a infer.Annotator) {
	a.Describe(&r, "A service an account runs itself, from boot and without a login.")
	a.SetToken("index", "SystemdUserUnit")
}

const userUnitMarker = "#pulumi-homelab#"

// asUnitOwner wraps a shell command so it runs as the account, talking to the account's own systemd.
// Everything in the home is read and written this way and never as root: the account controls
// those directories, and root would follow any link it put there.
// It exits 9 when there is no such account.
func asUnitOwner(user, command string) string {
	return "entry=$(getent passwd " + shellQuote(user) + ") || exit 9; " +
		"uid=$(printf %s \"$entry\" | cut -d: -f3); home=$(printf %s \"$entry\" | cut -d: -f6); " +
		"cd / && runuser -u " + shellQuote(user) + " -- env -i HOME=\"$home\" XDG_RUNTIME_DIR=\"/run/user/$uid\" " +
		"PATH=/usr/local/bin:/usr/bin:/bin sh -c " + shellQuote(command)
}

// userUnitPath is the unit file, as the account's own shell sees it.
func userUnitPath(name string) string {
	return `"$HOME"/.config/systemd/user/` + shellQuote(name+".service")
}

func userUnitReadCommand(user, name string) string {
	file := userUnitPath(name)
	// The account's systemd may not be up yet, and that is an answer: nothing of it is running.
	return "if test -e /var/lib/systemd/linger/" + shellQuote(user) + "; then echo linger; else echo none; fi; " +
		asUnitOwner(user, "test -f "+file+" || exit 8; printf '%s\\n' "+file+"; "+
			"if test -S \"$XDG_RUNTIME_DIR/systemd/private\"; then "+
			"systemctl --user show "+shellQuote(name+".service")+" --property=UnitFileState,ActiveState | tr '\\n' ' ' || exit 1; fi; "+
			"echo; stat -c '%a' "+file+" && echo "+shellQuote(userUnitMarker)+" && cat "+file)
}

// parseUserUnitRead reads the answer to userUnitReadCommand.
func parseUserUnitRead(out string) (SystemdUserUnitState, error) {
	head, unit, found := strings.Cut(out, userUnitMarker+"\n")
	lines := strings.Split(head, "\n")
	if !found || len(lines) != 5 {
		return SystemdUserUnitState{}, fmt.Errorf("unexpected answer about the unit: %q", head)
	}
	shown := systemd.ParseShow(strings.Join(strings.Fields(lines[2]), "\n"))
	active := shown["ActiveState"]
	return SystemdUserUnitState{
		Linger: lines[0] == "linger", Path: lines[1], Mode: mode.NormaliseMode(lines[3]), Unit: fileBody(unit),
		UnitFileState: shown["UnitFileState"], Enabled: strings.HasPrefix(shown["UnitFileState"], "enabled"),
		Started: active == "active" || active == "activating",
	}, nil
}

func readUserUnit(ctx context.Context, m *machine, user, name string) (*SystemdUserUnitState, error) {
	asked, err := m.ask(ctx, m.escalate(userUnitReadCommand(user, name)))
	if err != nil {
		return nil, err
	}
	if asked.code == 8 || asked.code == 9 {
		return nil, nil
	}
	if asked.code != 0 {
		return nil, fmt.Errorf("could not read %s's unit %s: %s", user, name, jscompat.Trim(asked.err))
	}
	read, err := parseUserUnitRead(asked.out)
	if err != nil {
		return nil, err
	}
	read.User, read.Name = user, name
	return &read, nil
}

func userUnitActsNeeded(current *SystemdUserUnitState, wanted SystemdUserUnitState) unitActs {
	if current == nil {
		return unitActs{rewrite: true, relabel: true, bounce: true}
	}
	return unitChanges(current.Unit, wanted.Unit, current.Mode, wanted.Mode,
		current.Enabled != wanted.Enabled, current.Started != wanted.Started)
}

// userUnitApplyCommand is the one command that makes current into wanted, or "" when there is
// nothing to do, and the unit file to feed it when it rewrites the unit (nil otherwise).
func userUnitApplyCommand(s SystemdUserUnitState, current *SystemdUserUnitState) (string, []byte) {
	acts := userUnitActsNeeded(current, s)
	managerNeeded := current == nil || !current.Linger || acts.relabel || acts.bounce
	if acts == (unitActs{}) && !managerNeeded {
		return "", nil
	}
	unit := shellQuote(s.Name + ".service")
	file := userUnitPath(s.Name)
	var steps []string
	if acts.rewrite {
		steps = append(steps, "set -e; umask 022; mkdir -p \"$HOME\"/.config/systemd/user",
			"new=$(mktemp "+file+".XXXXXXXX); trap 'rm -f -- \"$new\"' EXIT",
			writeFromStdin(`"$new"`), "chmod "+s.Mode+` "$new"`, `mv -T -- "$new" `+file)
		if managerNeeded {
			steps = append(steps, "systemctl --user daemon-reload")
		} else {
			steps = append(steps, `if test -S "$XDG_RUNTIME_DIR/systemd/private"; then systemctl --user daemon-reload; fi`)
		}
	} else if acts.chmod {
		steps = append(steps, "chmod "+s.Mode+" "+file)
	}
	if acts.relabel {
		verb := "disable"
		if s.Enabled {
			verb = "enable"
		}
		steps = append(steps, "systemctl --user "+verb+" "+unit)
	}
	if acts.bounce {
		verb := "stop"
		if s.Started {
			verb = "restart"
		}
		steps = append(steps, "systemctl --user "+verb+" "+unit)
	}
	var command string
	if len(steps) > 0 {
		command = asUnitOwner(s.User, strings.Join(steps, " && "))
	}
	if managerNeeded {
		// Starting user@UID.service waits until the account's systemd answers.
		manager := "loginctl enable-linger " + shellQuote(s.User) + " && systemctl start \"user@$(id -u " + shellQuote(s.User) + ").service\""
		if command != "" {
			manager += " && { " + command + "; }"
		}
		command = manager
	}
	if acts.rewrite {
		return command, []byte(s.Unit)
	}
	return command, nil
}

func userUnitWanted(a SystemdUserUnitArgs) SystemdUserUnitState {
	s := SystemdUserUnitState{User: a.User, Name: a.Name, Unit: fileBody(a.Unit), Enabled: true, Started: true, Mode: orDefault(a.Mode, "0644"), Linger: true}
	if a.Enabled != nil {
		s.Enabled = *a.Enabled
	}
	if a.Started != nil {
		s.Started = *a.Started
	}
	return s
}

func userUnitID(user, name string) string { return user + "/" + name }

func settleUserUnit(ctx context.Context, m *machine, wanted SystemdUserUnitState) (SystemdUserUnitState, error) {
	current, err := readUserUnit(ctx, m, wanted.User, wanted.Name)
	if err != nil {
		return wanted, err
	}
	if command, unitFile := userUnitApplyCommand(wanted, current); command != "" {
		if _, err := m.apply(ctx, command, unitFile); err != nil {
			return wanted, err
		}
		if unitFile != nil {
			digest := digestOf(unitFile)
			wanted.WrittenDigest = &digest
		}
	}
	actual, err := readUserUnit(ctx, m, wanted.User, wanted.Name)
	if err != nil {
		return wanted, err
	}
	if actual == nil {
		return wanted, fmt.Errorf("%s's unit %s is not on %s after writing it", wanted.User, wanted.Name, m.describe())
	}
	if wanted.Enabled && actual.UnitFileState == "static" {
		return wanted, fmt.Errorf("%s's unit %s has no [Install] section, so it cannot be enabled: add WantedBy=default.target, or set enabled: false", wanted.User, wanted.Name)
	}
	actual.WrittenDigest = wanted.WrittenDigest
	return *actual, nil
}

// Create writes, enables and starts as declared, and turns lingering on; the id is user/name.
func (SystemdUserUnit) Create(ctx context.Context, req infer.CreateRequest[SystemdUserUnitArgs]) (infer.CreateResponse[SystemdUserUnitState], error) {
	if deref(req.Inputs.CreateOnly) {
		return createOnlySystemdUserUnit(ctx, req.Inputs, req.DryRun)
	}
	wanted := userUnitWanted(req.Inputs)
	id := userUnitID(wanted.User, wanted.Name)
	if req.DryRun {
		return infer.CreateResponse[SystemdUserUnitState]{ID: id, Output: wanted}, nil
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.CreateResponse[SystemdUserUnitState]{}, err
	}
	state, err := settleUserUnit(ctx, m, wanted)
	if err != nil {
		return infer.CreateResponse[SystemdUserUnitState]{}, err
	}
	return infer.CreateResponse[SystemdUserUnitState]{ID: id, Output: state}, nil
}

// Read reports the unit as the account's systemd has it; its file gone, it is forgotten.
func (SystemdUserUnit) Read(ctx context.Context, req infer.ReadRequest[SystemdUserUnitArgs, SystemdUserUnitState]) (infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState], error) {
	if createOnlyRead(req.ID, req.Inputs.CreateOnly, req.State.CreateOnly) {
		return readOnlySystemdUserUnit(ctx, req)
	}
	user, name, ok := strings.Cut(req.ID, "/")
	if !ok || user == "" || name == "" {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, fmt.Errorf("a SystemdUserUnit's id is user/name, not %q", req.ID)
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, err
	}
	actual, err := readUserUnit(ctx, m, user, name)
	if err != nil || actual == nil {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, err
	}
	inputs := req.Inputs
	if req.State.Name == "" {
		inputs = SystemdUserUnitArgs{User: user, Name: name, Unit: actual.Unit, Enabled: &actual.Enabled, Started: &actual.Started, Mode: &actual.Mode}
	}
	actual.WrittenDigest = req.State.WrittenDigest
	return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{ID: req.ID, Inputs: inputs, State: *actual}, nil
}

// droppingCreateOnly is the one policy change made in place: a create-only unit becomes managed.
func droppingCreateOnly(state, inputs *bool) bool {
	return deref(state) && !deref(inputs)
}

// userUnitAsDeclared says whether the unit is already as declared, lingering included, so that
// dropping createOnly needs nothing done on the machine.
func userUnitAsDeclared(old, wanted SystemdUserUnitState) bool {
	return old.Linger && old.User == wanted.User && old.Name == wanted.Name &&
		userUnitActsNeeded(&old, wanted) == (unitActs{})
}

// adoptUserUnitDigest gives a create-only unit that becomes managed the digest a provider write
// would have recorded, so a later rename or delete removes it. It reads the unit and changes
// nothing; when the file is gone or no longer holds the unit in state (edited outside Pulumi), no
// digest is invented and deletion keeps warning and leaving the file in place.
func adoptUserUnitDigest(ctx context.Context, s SystemdUserUnitState) (*string, error) {
	m, err := machineFrom(ctx)
	if err != nil {
		return nil, err
	}
	current, err := readUserUnit(ctx, m, s.User, s.Name)
	if err != nil || current == nil || current.Unit != s.Unit {
		return nil, err
	}
	digest := digestOf([]byte(s.Unit))
	return &digest, nil
}

// Update settles the unit in place. Dropping createOnly hands the unit to the managed path: when
// nothing else changed only the policy in state changes, otherwise the unit is settled as declared.
func (SystemdUserUnit) Update(ctx context.Context, req infer.UpdateRequest[SystemdUserUnitArgs, SystemdUserUnitState]) (infer.UpdateResponse[SystemdUserUnitState], error) {
	dropping := droppingCreateOnly(req.State.CreateOnly, req.Inputs.CreateOnly)
	if !dropping && (deref(req.Inputs.CreateOnly) || deref(req.State.CreateOnly)) {
		if err := keepCreateOnly(req.Inputs.CreateOnly); err != nil {
			return infer.UpdateResponse[SystemdUserUnitState]{}, err
		}
		result, err := createOnlySystemdUserUnit(ctx, req.Inputs, req.DryRun)
		return infer.UpdateResponse[SystemdUserUnitState]{Output: result.Output}, err
	}
	wanted := userUnitWanted(req.Inputs)
	wanted.WrittenDigest = req.State.WrittenDigest
	if dropping {
		managed := false
		wanted.CreateOnly = &managed
		if userUnitAsDeclared(req.State, wanted) {
			state := req.State
			state.CreateOnly = &managed
			if state.WrittenDigest == nil && !req.DryRun {
				digest, err := adoptUserUnitDigest(ctx, state)
				if err != nil {
					return infer.UpdateResponse[SystemdUserUnitState]{}, err
				}
				state.WrittenDigest = digest
			}
			return infer.UpdateResponse[SystemdUserUnitState]{Output: state}, nil
		}
	}
	if req.DryRun {
		if req.State.Linger {
			userUnitActsNeeded(&req.State, wanted).reportPreview(ctx)
		}
		wanted.Path, wanted.UnitFileState = req.State.Path, req.State.UnitFileState
		return infer.UpdateResponse[SystemdUserUnitState]{Output: wanted}, nil
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.UpdateResponse[SystemdUserUnitState]{}, err
	}
	state, err := settleUserUnit(ctx, m, wanted)
	if dropping && state.Path == "" {
		state.Path = req.State.Path
	}
	state.CreateOnly = wanted.CreateOnly
	return infer.UpdateResponse[SystemdUserUnitState]{Output: state}, err
}

// Diff: another account or name replaces (delete before replace); the rest updates. Dropping
// createOnly is always an in-place update, reported along with whatever else changed.
func (SystemdUserUnit) Diff(ctx context.Context, req infer.DiffRequest[SystemdUserUnitArgs, SystemdUserUnitState]) (p.DiffResponse, error) {
	dropping := droppingCreateOnly(req.State.CreateOnly, req.Inputs.CreateOnly)
	if !dropping && (deref(req.Inputs.CreateOnly) || deref(req.State.CreateOnly)) {
		return diffOnlySystemdUserUnit(ctx, req)
	}
	old, wanted := req.State, userUnitWanted(req.Inputs)
	changed := userUnitActsNeeded(&old, wanted) != (unitActs{}) || !old.Linger
	var replaces []string
	if old.User != wanted.User {
		replaces = append(replaces, "user")
	}
	if old.Name != wanted.Name {
		replaces = append(replaces, "name")
	}
	diff := diffOf(changed || dropping, true, replaces...)
	if dropping {
		diff.DetailedDiff["createOnly"] = p.PropertyDiff{Kind: p.Update}
	}
	return diff, nil
}

// Delete stops and disables the unit and removes its file if it is still the one that was written.
// Lingering stays on, because other services of the account may rely on it.
func (SystemdUserUnit) Delete(ctx context.Context, req infer.DeleteRequest[SystemdUserUnitState]) (infer.DeleteResponse, error) {
	if createOnlyRead(req.ID, nil, req.State.CreateOnly) {
		return infer.DeleteResponse{}, nil
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.DeleteResponse{}, err
	}
	s := req.State
	if s.WrittenDigest == nil {
		warnRetained(ctx, s.Path, "state has no digest from a provider write")
		return infer.DeleteResponse{}, nil
	}
	remove := stagedFileDeleteCommand(s.Path, *s.WrittenDigest, "",
		"systemctl --user disable --now -- "+shellQuote(s.Name+".service")+statusForUnitDelete(15),
		"systemctl --user daemon-reload"+statusForUnitDelete(16))
	command := "systemctl start \"user@$(id -u " + shellQuote(s.User) + ").service\" 2>/dev/null; " + asUnitOwner(s.User, remove)
	result, err := m.commandResult(ctx, "remove user unit", m.escalate(command), 9, 10, 11, 14, 15, 16)
	if err != nil {
		return infer.DeleteResponse{}, err
	}
	switch result.code {
	case 10, 11, 14:
		warnRetained(ctx, s.Path, "its contents cannot be verified against state")
	case 15:
		return infer.DeleteResponse{}, fmt.Errorf("systemctl --user disable --now of %s's %s on %s failed", s.User, s.Name, m.describe())
	case 16:
		return infer.DeleteResponse{}, fmt.Errorf("systemctl --user daemon-reload for %s on %s failed", s.User, m.describe())
	}
	return infer.DeleteResponse{}, nil
}
