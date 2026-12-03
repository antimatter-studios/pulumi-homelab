package homelab

import (
	"context"
	"fmt"
	"strings"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

func inspectSeedInstaller(ctx context.Context, a OfficialInstallArgs, preview bool) (seedObservation, error) {
	home := deref(a.Home)
	if !validSeedPath(home) || !validSeedPath(a.Bin) || !strings.HasPrefix(a.Bin, home+"/") {
		return seedObservation{}, fmt.Errorf("createOnly installer %s: executable must be beneath an absolute, clean home path", a.Account)
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return seedObservation{}, err
	}
	seed := seedRequest{Path: a.Bin, Kind: "file"}
	if preview {
		// In a fresh preview the account may only exist in the plan.
		actual, err := lookupSeedUser(ctx, m, a.Account)
		if err != nil {
			return seedObservation{}, err
		}
		if err := verifySeedUser(UserState{Name: a.Account, Home: home}, actual); err != nil {
			return seedObservation{}, err
		}
	} else {
		seed.Kind, seed.Publish = "installer", true
		seed.Account, seed.Home, seed.Installer = a.Account, home, deref(a.Installer)
	}
	found, err := seedEntry(ctx, m, seed)
	if err != nil {
		return seedObservation{}, err
	}
	if preview && found.present() {
		if found.Blocked != "" {
			retainedDifference(ctx, a.Bin, "parent directory type")
		} else if found.Kind != "symlink" && (found.Kind != "file" || !found.Executable) {
			retainedDifference(ctx, a.Bin, "executable type or mode")
		}
	}
	return found, nil
}

func createOnlyOfficialInstall(ctx context.Context, a OfficialInstallArgs, preview bool) (infer.CreateResponse[OfficialInstallState], error) {
	found, err := inspectSeedInstaller(ctx, a, preview)
	if err != nil {
		return infer.CreateResponse[OfficialInstallState]{}, err
	}
	version := ""
	if found.present() {
		version = "present"
	}
	s := installState(a, version)
	s.CreateOnly = onlyFlag()
	return infer.CreateResponse[OfficialInstallState]{ID: a.Account + ":" + a.Bin, Output: s}, nil
}

func readOnlyOfficialInstall(ctx context.Context, req infer.ReadRequest[OfficialInstallArgs, OfficialInstallState]) (infer.ReadResponse[OfficialInstallArgs, OfficialInstallState], error) {
	id := strings.TrimPrefix(req.ID, createOnlyImportPrefix)
	a, s := req.Inputs, req.State
	if a.Bin == "" && s.Bin == "" {
		parts := strings.SplitN(id, "@", 3)
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return infer.ReadResponse[OfficialInstallArgs, OfficialInstallState]{}, fmt.Errorf("official install import ID must be name@account@bin")
		}
		a.Account, a.Bin = parts[1], parts[2]
	}
	if a.Bin == "" {
		a.Account, a.Bin, a.Home = s.Account, s.Bin, s.Home
	}
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.ReadResponse[OfficialInstallArgs, OfficialInstallState]{}, err
	}
	actual, err := lookupSeedUser(ctx, m, a.Account)
	if err != nil || actual == nil {
		return infer.ReadResponse[OfficialInstallArgs, OfficialInstallState]{}, err
	}
	if a.Home == nil {
		a.Home = &actual.Home
	}
	if err := verifySeedUser(UserState{Name: a.Account, Home: *a.Home}, actual); err != nil {
		return infer.ReadResponse[OfficialInstallArgs, OfficialInstallState]{}, err
	}
	found, err := seedEntry(ctx, m, seedRequest{Path: a.Bin})
	if err != nil || !found.present() {
		return infer.ReadResponse[OfficialInstallArgs, OfficialInstallState]{}, err
	}
	if s.Bin == "" {
		s = installState(a, "present")
	}
	a.CreateOnly, s.CreateOnly = onlyFlag(), onlyFlag()
	return infer.ReadResponse[OfficialInstallArgs, OfficialInstallState]{ID: a.Account + ":" + a.Bin, Inputs: a, State: s}, nil
}

func diffOnlyOfficialInstall(ctx context.Context, req infer.DiffRequest[OfficialInstallArgs, OfficialInstallState]) (p.DiffResponse, error) {
	old, wanted := req.State, req.Inputs
	replacement := ""
	if old.Account != wanted.Account {
		replacement = "account"
	} else if old.Bin != wanted.Bin {
		replacement = "bin"
	}
	found, err := inspectSeedInstaller(ctx, wanted, true)
	if err != nil {
		return p.DiffResponse{}, err
	}
	changed := deref(old.Installer) != deref(wanted.Installer)
	if found.present() && old.Installer != nil && changed && replacement == "" {
		retainedDifference(ctx, wanted.Bin, "installer")
	}
	return seedDiff(old.CreateOnly, wanted.CreateOnly, replacement,
		!found.present() || changed || deref(old.Home) != deref(wanted.Home))
}
