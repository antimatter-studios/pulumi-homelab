package homelab

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/antimatter-studios/pulumi-homelab/provider/getent"
	"github.com/antimatter-studios/pulumi-homelab/provider/mode"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

// Unit links are seeded with the same exclusive publication as the file.
// systemctl enable can remove or replace links and process other units via
// Also=. Support the three dependency-link directives without invoking it.
func seedUnitLinks(s SystemdUserUnitState, account *getent.UserRead) ([]seedRequest, error) {
	directives := map[string]string{"WantedBy": ".wants", "RequiredBy": ".requires", "UpheldBy": ".upholds"}
	entries := make(map[string][]string, len(directives))
	var section string
	for line := range strings.SplitSeq(s.Unit, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = line
		}
		if section != "[Install]" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || line == "" || line == "[Install]" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if _, supported := directives[key]; !ok || !supported {
			return nil, fmt.Errorf("createOnly %s: unsupported [Install] directive; use WantedBy, RequiredBy or UpheldBy", s.Path)
		}
		if strings.TrimSpace(value) == "" {
			entries[key] = nil
		} else {
			entries[key] = append(entries[key], strings.Fields(value)...)
		}
	}
	var links []seedRequest
	for _, key := range []string{"WantedBy", "RequiredBy", "UpheldBy"} {
		for _, target := range entries[key] {
			if !unitName.MatchString(target) || !strings.Contains(target, ".") || target == "." || target == ".." {
				return nil, fmt.Errorf("createOnly %s: [Install] requires literal systemd unit names", s.Path)
			}
			links = append(links, seedRequest{Path: path.Join(path.Dir(s.Path), target+directives[key], path.Base(s.Path)),
				Kind: "symlink", Target: s.Path, Owner: account.Name, Group: account.Group, LinkTarget: true, Parents: true})
		}
	}
	if s.Enabled && len(links) == 0 {
		return nil, fmt.Errorf("createOnly %s: enabled requires a dependency in [Install]", s.Path)
	}
	return links, nil
}

func unitSeed(s SystemdUserUnitState, account *getent.UserRead) seedRequest {
	return seedRequest{Path: s.Path, Kind: "file", Body: []byte(s.Unit), Digest: true,
		Owner: account.Name, Group: account.Group, Mode: mode.NormaliseMode(s.Mode), Parents: true,
		Alternates: otherUserUnits(account, path.Base(s.Path))}
}

func otherUserUnits(account *getent.UserRead, name string) []string {
	runtime := "/run/user/" + strconv.Itoa(deref(account.UID)) + "/systemd"
	bases := []string{
		path.Join(account.Home, ".config/systemd/user.control"),
		path.Join(account.Home, ".local/share/systemd/user"),
		runtime + "/user.control", runtime + "/transient", runtime + "/generator.early",
		runtime + "/user", runtime + "/generator", runtime + "/generator.late",
		"/run/systemd/user", "/etc/systemd/user", "/etc/xdg/systemd/user",
		"/usr/local/share/systemd/user", "/usr/share/systemd/user",
		"/usr/local/lib/systemd/user", "/usr/lib/systemd/user",
	}
	for i, base := range bases {
		bases[i] = path.Join(base, name)
	}
	return bases
}

func seedUnitPath(account *getent.UserRead, name string) (string, error) {
	if bad := unitRefusal(name); bad != "" {
		return "", fmt.Errorf("createOnly user unit: %s", bad)
	}
	if !validSeedPath(account.Home) {
		return "", fmt.Errorf("createOnly account %s: invalid home path", account.Name)
	}
	return path.Join(account.Home, ".config/systemd/user", name+".service"), nil
}

// ListUnits only queries the manager's in-memory state. Unlike show, it does
// not load the unit or read its file as a side effect of a preview.
func seedUnitActivity(ctx context.Context, m *machine, s SystemdUserUnitState) (loaded, active bool, err error) {
	cmd := asUnitOwner(s.User, "test -S \"$XDG_RUNTIME_DIR/systemd/private\" || exit 8; "+
		"systemctl --user list-units --all --full --plain --no-legend --no-pager -- "+shellQuote(s.Name+".service"))
	result, err := m.commandResult(ctx, "inspect user manager", m.escalate(cmd), 8)
	if err != nil || result.code == 8 {
		return false, false, err
	}
	for line := range strings.SplitSeq(result.out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == s.Name+".service" && f[1] != "not-found" {
			return true, f[2] == "active" || f[2] == "activating", nil
		}
	}
	return false, false, nil
}

func inspectSeedUnit(ctx context.Context, m *machine, s SystemdUserUnitState, account *getent.UserRead, preview bool) (bool, error) {
	seed := unitSeed(s, account)
	found, err := seedEntry(ctx, m, seed)
	if err != nil {
		return false, err
	}
	if !preview && found.present() {
		if found.Blocked != "" {
			return false, fmt.Errorf("createOnly %s: parent %s is not a real directory", s.Path, found.Blocked)
		}
		return true, nil
	}
	if preview {
		reportSeed(ctx, seed, found)
	}
	loaded, active, err := seedUnitActivity(ctx, m, s)
	if err != nil {
		return false, err
	}
	if found.present() || loaded {
		if preview {
			if loaded && !found.present() {
				retainedDifference(ctx, s.Path, "unit definition location")
			}
			if active != s.Started {
				retainedDifference(ctx, s.Path, "running state")
			}
			if links, err := seedUnitLinks(s, account); err == nil {
				for _, link := range links {
					entry, err := seedEntry(ctx, m, link)
					if err != nil {
						return false, err
					}
					if entry.present() != s.Enabled {
						retainedDifference(ctx, link.Path, "enablement link presence")
					} else if entry.present() {
						reportSeed(ctx, link, entry)
					}
				}
			}
		}
		return true, nil
	}
	if preview {
		return false, nil
	}

	var links []seedRequest
	if s.Enabled {
		links, err = seedUnitLinks(s, account)
		if err != nil {
			return false, err
		}
	}
	seed.Publish = true
	found, err = seedEntry(ctx, m, seed)
	if err != nil || !found.Created {
		return found.present(), err
	}
	if s.Enabled || s.Started {
		uid := strconv.Itoa(*account.UID)
		manager := "loginctl enable-linger -- " + shellQuote(s.User) +
			" && systemctl start -- " + shellQuote("user@"+uid+".service")
		if _, err := m.commandResult(ctx, "start user manager", m.escalate(manager)); err != nil {
			return true, err
		}
	}
	for _, link := range links {
		link.Publish = true
		if _, err := seedEntry(ctx, m, link); err != nil {
			return true, err
		}
	}
	if s.Started {
		cmd := asUnitOwner(s.User, "systemctl --user start -- "+shellQuote(s.Name+".service"))
		if _, err := m.commandResult(ctx, "start newly seeded user unit", m.escalate(cmd)); err != nil {
			return true, err
		}
	}
	return true, nil
}

func createOnlySystemdUserUnit(ctx context.Context, a SystemdUserUnitArgs, preview bool) (infer.CreateResponse[SystemdUserUnitState], error) {
	s := userUnitWanted(a)
	s.CreateOnly = onlyFlag()
	id := userUnitID(s.User, s.Name)
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.CreateResponse[SystemdUserUnitState]{}, err
	}
	account, err := lookupSeedUser(ctx, m, s.User)
	if err != nil {
		return infer.CreateResponse[SystemdUserUnitState]{}, err
	}
	if account == nil && preview {
		return infer.CreateResponse[SystemdUserUnitState]{ID: id, Output: s}, nil
	}
	if account == nil || account.UID == nil {
		return infer.CreateResponse[SystemdUserUnitState]{}, fmt.Errorf("createOnly unit %s: account identity is unavailable", id)
	}
	s.Path, err = seedUnitPath(account, s.Name)
	if err != nil {
		return infer.CreateResponse[SystemdUserUnitState]{}, err
	}
	_, err = inspectSeedUnit(ctx, m, s, account, preview)
	return infer.CreateResponse[SystemdUserUnitState]{ID: id, Output: s}, err
}

func readOnlySystemdUserUnit(ctx context.Context, req infer.ReadRequest[SystemdUserUnitArgs, SystemdUserUnitState]) (infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState], error) {
	id := strings.TrimPrefix(req.ID, createOnlyImportPrefix)
	user, name, ok := strings.Cut(id, "/")
	if !ok || user == "" || name == "" {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, fmt.Errorf("a SystemdUserUnit's id is user/name")
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, err
	}
	account, err := lookupSeedUser(ctx, m, user)
	if err != nil || account == nil {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, err
	}
	file, err := seedUnitPath(account, name)
	if err != nil {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, err
	}
	a, s := req.Inputs, req.State
	if s.Path != "" && s.Path != file {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, fmt.Errorf("createOnly account %s: home path changed", user)
	}
	found, err := seedEntry(ctx, m, seedRequest{Path: file, Alternates: otherUserUnits(account, path.Base(file))})
	if err != nil {
		return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, err
	}
	if !found.present() {
		loaded, _, err := seedUnitActivity(ctx, m, SystemdUserUnitState{User: user, Name: name})
		if err != nil || !loaded {
			return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{}, err
		}
	}
	if a.Name == "" {
		a = SystemdUserUnitArgs{User: user, Name: name}
		if found.Kind == "file" {
			a.Mode = &found.Mode
		}
	}
	if s.Name == "" {
		s = userUnitWanted(a)
		s.Unit = a.Unit
	}
	a.CreateOnly, s.CreateOnly = onlyFlag(), onlyFlag()
	s.Path, s.WrittenDigest = file, nil
	return infer.ReadResponse[SystemdUserUnitArgs, SystemdUserUnitState]{ID: id, Inputs: a, State: s}, nil
}

func diffOnlySystemdUserUnit(ctx context.Context, req infer.DiffRequest[SystemdUserUnitArgs, SystemdUserUnitState]) (p.DiffResponse, error) {
	old, wanted := req.State, userUnitWanted(req.Inputs)
	replacement := ""
	if old.User != wanted.User {
		replacement = "user"
	} else if old.Name != wanted.Name {
		replacement = "name"
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return p.DiffResponse{}, err
	}
	account, err := lookupSeedUser(ctx, m, wanted.User)
	if err != nil {
		return p.DiffResponse{}, err
	}
	present := false
	if account != nil {
		wanted.Path, err = seedUnitPath(account, wanted.Name)
		if err != nil {
			return p.DiffResponse{}, err
		}
		if replacement == "" && old.Path != "" && old.Path != wanted.Path {
			return p.DiffResponse{}, fmt.Errorf("createOnly account %s: home path changed", wanted.User)
		}
		present, err = inspectSeedUnit(ctx, m, wanted, account, true)
		if err != nil {
			return p.DiffResponse{}, err
		}
	}
	return seedDiff(old.CreateOnly, req.Inputs.CreateOnly, replacement,
		!present || old.Unit != wanted.Unit || old.Mode != wanted.Mode || old.Enabled != wanted.Enabled || old.Started != wanted.Started)
}
