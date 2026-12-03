package homelab

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/antimatter-studios/pulumi-homelab/provider/getent"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

func lookupSeedUser(ctx context.Context, m *machine, name string) (*getent.UserRead, error) {
	if name == "" || strings.ContainsAny(name, ":/\x00\n") {
		return nil, fmt.Errorf("createOnly requires a valid account name")
	}
	q := shellQuote(name)
	r, err := m.commandResult(ctx, "getent passwd", "getent passwd -- "+q, 2)
	if err != nil || r.code == 2 {
		return nil, err
	}
	actualName, _, _ := strings.Cut(r.out, ":")
	if actualName != name || strings.Count(strings.TrimSuffix(r.out, "\n"), "\n") != 0 {
		return nil, fmt.Errorf("createOnly account %s: ambiguous account identity", name)
	}
	groups, err := m.commandResult(ctx, "read account groups", "id -nG -- "+q+" && id -gn -- "+q)
	if err != nil {
		return nil, err
	}
	actual := getent.ParseUserRead(name, strings.TrimSuffix(r.out, "\n")+"\n"+groups.out)
	return &actual, nil
}

func verifySeedUser(wanted UserState, actual *getent.UserRead) error {
	if actual == nil {
		return nil
	}
	if actual.UID == nil || (wanted.Uid != nil && deref(wanted.Uid) != *actual.UID) {
		return fmt.Errorf("createOnly account %s: uid does not match; dependent provisioning is blocked", wanted.Name)
	}
	if wanted.Group != nil && *wanted.Group != actual.Group {
		return fmt.Errorf("createOnly account %s: primary group does not match; dependent provisioning is blocked", wanted.Name)
	}
	if wanted.Home != actual.Home {
		return fmt.Errorf("createOnly account %s: home path does not match the declared %s; dependent provisioning is blocked", wanted.Name, wanted.Home)
	}
	return nil
}

func seedUserCommand(s UserState) string {
	args := []string{"useradd", "--system", "--no-log-init", "--no-create-home",
		"--shell", shellQuote(s.Shell), "--home-dir", shellQuote(s.Home)}
	if s.Uid != nil {
		args = append(args, "--uid", fmt.Sprint(*s.Uid))
	}
	if s.Group != nil {
		args = append(args, "--gid", shellQuote(*s.Group))
	}
	if len(s.Groups) != 0 {
		args = append(args, "--groups", shellQuote(strings.Join(s.Groups, ",")))
	}
	return strings.Join(append(args, "--", shellQuote(s.Name)), " ")
}

func inspectSeedUser(ctx context.Context, m *machine, wanted UserState, preview bool) (*getent.UserRead, bool, error) {
	actual, err := lookupSeedUser(ctx, m, wanted.Name)
	if err != nil {
		return nil, false, err
	}
	if actual == nil && !preview {
		// useradd holds the account database lock and refuses a duplicate.
		// A racing successful creation is only accepted after verification.
		add, err := m.commandResult(ctx, "create account", m.escalate(seedUserCommand(wanted)), 9)
		if err != nil {
			return nil, false, err
		}
		actual, err = lookupSeedUser(ctx, m, wanted.Name)
		if err != nil {
			return nil, false, err
		}
		if actual == nil {
			return nil, false, fmt.Errorf("createOnly account %s: missing after useradd (exit %d)", wanted.Name, add.code)
		}
	}
	if err := verifySeedUser(wanted, actual); err != nil {
		return nil, false, err
	}
	if actual == nil {
		return nil, false, nil
	}
	if preview {
		if wanted.Shell != actual.Shell {
			retainedDifference(ctx, wanted.Home, "account shell")
		}
		if len(groupsToLose(actual.Groups, wanted.Groups)) != 0 || len(groupsToLose(wanted.Groups, actual.Groups)) != 0 {
			retainedDifference(ctx, wanted.Home, "supplementary groups")
		}
	}
	if !wanted.CreateHome {
		return actual, true, nil
	}
	seed := seedRequest{Path: wanted.Home, Kind: "directory", Mode: "0700",
		Owner: actual.Name, Group: actual.Group, Publish: !preview}
	found, err := seedEntry(ctx, m, seed)
	if err != nil {
		return nil, false, err
	}
	if preview {
		reportSeed(ctx, seed, found)
	}
	return actual, found.present(), nil
}

func createOnlyUser(ctx context.Context, a UserArgs, preview bool) (infer.CreateResponse[UserState], error) {
	s := userWanted(a)
	if !validSeedPath(s.Home) {
		return infer.CreateResponse[UserState]{}, fmt.Errorf("createOnly account %s requires an absolute, clean home path", s.Name)
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.CreateResponse[UserState]{}, err
	}
	actual, _, err := inspectSeedUser(ctx, m, s, preview)
	if err != nil {
		return infer.CreateResponse[UserState]{}, err
	}
	if actual != nil {
		group := actual.Group
		s.Uid, s.Group = actual.UID, &group
	}
	s.CreateOnly = onlyFlag()
	return infer.CreateResponse[UserState]{ID: s.Name, Output: s}, nil
}

func readOnlyUser(ctx context.Context, req infer.ReadRequest[UserArgs, UserState]) (infer.ReadResponse[UserArgs, UserState], error) {
	id := strings.TrimPrefix(req.ID, createOnlyImportPrefix)
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.ReadResponse[UserArgs, UserState]{}, err
	}
	actual, err := lookupSeedUser(ctx, m, id)
	if err != nil || actual == nil {
		return infer.ReadResponse[UserArgs, UserState]{}, err
	}
	a, s := req.Inputs, req.State
	if a.Name == "" {
		if s.Name == "" {
			a = UserArgs{Name: id, Uid: actual.UID, Shell: actual.Shell, Home: &actual.Home, Groups: actual.Groups, Group: &actual.Group}
		} else {
			a = UserArgs{Name: id, Uid: s.Uid, Shell: s.Shell, Home: &s.Home, Groups: s.Groups, Group: s.Group,
				CreateHome: &s.CreateHome, AllowGroupRemoval: &s.AllowGroupRemoval}
		}
	}
	wanted := userWanted(a)
	if s.Name == "" {
		s = withActual(wanted, actual)
	}
	if wanted.Uid == nil {
		wanted.Uid = s.Uid
	}
	if wanted.Group == nil {
		wanted.Group = s.Group
	}
	if err := verifySeedUser(wanted, actual); err != nil {
		return infer.ReadResponse[UserArgs, UserState]{}, err
	}
	a.CreateOnly, s.CreateOnly = onlyFlag(), onlyFlag()
	return infer.ReadResponse[UserArgs, UserState]{ID: id, Inputs: a, State: s}, nil
}

func diffOnlyUser(ctx context.Context, req infer.DiffRequest[UserArgs, UserState]) (p.DiffResponse, error) {
	old, wanted := req.State, userWanted(req.Inputs)
	replacement := ""
	if old.Name != wanted.Name {
		replacement = "name"
	} else {
		// Remember the previously verified identity when the declaration did
		// not request specific IDs. This catches account reuse after refresh.
		if wanted.Uid == nil {
			wanted.Uid = old.Uid
		}
		if wanted.Group == nil {
			wanted.Group = old.Group
		}
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return p.DiffResponse{}, err
	}
	actual, homeReady, err := inspectSeedUser(ctx, m, wanted, true)
	if err != nil {
		return p.DiffResponse{}, err
	}
	changed := actual == nil || !homeReady || !slices.Equal(wanted.Groups, old.Groups) ||
		old.Shell != wanted.Shell || old.Home != wanted.Home || old.CreateHome != wanted.CreateHome
	return seedDiff(old.CreateOnly, req.Inputs.CreateOnly, replacement, changed)
}
