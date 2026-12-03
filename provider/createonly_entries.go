package homelab

import (
	"context"
	"fmt"
	"strings"

	"github.com/antimatter-studios/pulumi-homelab/provider/mode"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

func directorySeed(s DirectoryState) seedRequest {
	return seedRequest{Path: s.Path, Kind: "directory", Mode: s.Mode, Owner: s.Owner, Group: s.Group, Parents: true}
}

func createOnlyDirectory(ctx context.Context, a DirectoryArgs, preview bool) (infer.CreateResponse[DirectoryState], error) {
	s, err := wantedDirectory(a)
	if err != nil {
		return infer.CreateResponse[DirectoryState]{}, err
	}
	s.CreateOnly = onlyFlag()
	return seedApply(ctx, directorySeed(s), a.Path, s, preview)
}

func readOnlyDirectory(ctx context.Context, req infer.ReadRequest[DirectoryArgs, DirectoryState]) (infer.ReadResponse[DirectoryArgs, DirectoryState], error) {
	id := strings.TrimPrefix(req.ID, createOnlyImportPrefix)
	found, err := observeSeed(ctx, seedRequest{Path: id})
	if err != nil || !found.present() {
		return infer.ReadResponse[DirectoryArgs, DirectoryState]{}, err
	}
	a, s := req.Inputs, req.State
	if a.Path == "" {
		a.Path = id
		if found.Kind == "directory" {
			a.Mode, a.Owner, a.Group = &found.Mode, &found.Owner, &found.Group
		}
	}
	if s.Path == "" {
		s, err = wantedDirectory(a)
		if err != nil {
			return infer.ReadResponse[DirectoryArgs, DirectoryState]{}, err
		}
	}
	a.CreateOnly, s.CreateOnly = onlyFlag(), onlyFlag()
	return infer.ReadResponse[DirectoryArgs, DirectoryState]{ID: id, Inputs: a, State: s}, nil
}

func diffOnlyDirectory(ctx context.Context, req infer.DiffRequest[DirectoryArgs, DirectoryState]) (p.DiffResponse, error) {
	wanted, err := wantedDirectory(req.Inputs)
	if err != nil {
		return p.DiffResponse{}, err
	}
	old := req.State
	replacement := ""
	if old.Path != wanted.Path {
		replacement = "path"
	}
	seed := directorySeed(wanted)
	found, err := observeSeed(ctx, seed)
	if err != nil {
		return p.DiffResponse{}, err
	}
	reportSeed(ctx, seed, found)
	return seedDiff(old.CreateOnly, req.Inputs.CreateOnly, replacement,
		!found.present() || old.Mode != wanted.Mode || old.Owner != wanted.Owner || old.Group != wanted.Group)
}

func managedFileSeed(w wantedFile) seedRequest {
	return seedRequest{Path: w.path, Kind: "file", Mode: mode.NormaliseMode(w.mode), Owner: w.owner, Group: w.group,
		Body: []byte(fileBody(w.content)), Digest: true, Parents: true}
}

func createOnlyManagedFile(ctx context.Context, a ManagedFileArgs, preview bool) (infer.CreateResponse[ManagedFileState], error) {
	w := wantedOf(a)
	s := w.state()
	s.CreateOnly = onlyFlag()
	seed := managedFileSeed(w)
	seed.Publish = !preview
	m, err := machineFrom(ctx)
	if err != nil {
		return infer.CreateResponse[ManagedFileState]{}, err
	}
	found, err := seedEntry(ctx, m, seed)
	if err != nil {
		return infer.CreateResponse[ManagedFileState]{}, err
	}
	if preview {
		reportSeed(ctx, seed, found)
	}
	if found.Created && w.reloadSystemd {
		if _, err := m.commandResult(ctx, "reload systemd", m.escalate("systemctl daemon-reload")); err != nil {
			return infer.CreateResponse[ManagedFileState]{}, err
		}
	}
	return infer.CreateResponse[ManagedFileState]{ID: w.path, Output: s}, nil
}

func readOnlyManagedFile(ctx context.Context, req infer.ReadRequest[ManagedFileArgs, ManagedFileState]) (infer.ReadResponse[ManagedFileArgs, ManagedFileState], error) {
	id := strings.TrimPrefix(req.ID, createOnlyImportPrefix)
	found, err := observeSeed(ctx, seedRequest{Path: id})
	if err != nil || !found.present() {
		return infer.ReadResponse[ManagedFileArgs, ManagedFileState]{}, err
	}
	a, s := req.Inputs, req.State
	if a.Path == "" {
		a.Path = id
		if found.Kind == "file" {
			a.Mode, a.Owner, a.Group = &found.Mode, &found.Owner, &found.Group
		}
	}
	if s.Path == "" {
		s = wantedOf(a).state()
		s.Digest = ""
	}
	a.CreateOnly, s.CreateOnly = onlyFlag(), onlyFlag()
	s.WrittenDigest = nil
	return infer.ReadResponse[ManagedFileArgs, ManagedFileState]{ID: id, Inputs: a, State: s}, nil
}

func diffOnlyManagedFile(ctx context.Context, req infer.DiffRequest[ManagedFileArgs, ManagedFileState]) (p.DiffResponse, error) {
	w := wantedOf(req.Inputs)
	wanted, old := w.state(), req.State
	replacement := ""
	if old.Path != wanted.Path {
		replacement = "path"
	}
	seed := managedFileSeed(w)
	found, err := observeSeed(ctx, seed)
	if err != nil {
		return p.DiffResponse{}, err
	}
	reportSeed(ctx, seed, found)
	return seedDiff(old.CreateOnly, req.Inputs.CreateOnly, replacement,
		!found.present() || old.Digest != wanted.Digest || old.Mode != wanted.Mode || old.Owner != wanted.Owner ||
			old.Group != wanted.Group || deref(old.ReloadSystemd) != w.reloadSystemd)
}

func symlinkSeed(a SymlinkArgs) seedRequest {
	launcher := deref(a.AcceptLauncherScript)
	return seedRequest{Path: a.Path, Kind: "symlink", Target: a.Target, LinkTarget: true, Parents: true,
		Launcher: launcher, Digest: launcher}
}

func createOnlySymlink(ctx context.Context, a SymlinkArgs, preview bool) (infer.CreateResponse[SymlinkState], error) {
	if a.Target == "" {
		return infer.CreateResponse[SymlinkState]{}, fmt.Errorf("createOnly %s: symlink target is required", a.Path)
	}
	s := symlinkStateOf(a)
	s.CreateOnly = onlyFlag()
	return seedApply(ctx, symlinkSeed(a), a.Path, s, preview)
}

func readOnlySymlink(ctx context.Context, req infer.ReadRequest[SymlinkArgs, SymlinkState]) (infer.ReadResponse[SymlinkArgs, SymlinkState], error) {
	id := strings.TrimPrefix(req.ID, createOnlyImportPrefix)
	a, s := req.Inputs, req.State
	// A declared filesystem path can also end in @launcher.
	if a.Path == "" && s.Path == "" {
		var launcher bool
		id, launcher = strings.CutSuffix(id, "@launcher")
		a.AcceptLauncherScript = &launcher
	}
	if a.Path == "" {
		a.Path = id
	}
	found, err := observeSeed(ctx, symlinkSeed(a))
	if err != nil || !found.present() {
		return infer.ReadResponse[SymlinkArgs, SymlinkState]{}, err
	}
	if s.Path == "" {
		if a.Target == "" {
			a.Target = deref(found.Target)
		}
		s = symlinkStateOf(a)
	}
	a.CreateOnly, s.CreateOnly = onlyFlag(), onlyFlag()
	return infer.ReadResponse[SymlinkArgs, SymlinkState]{ID: id, Inputs: a, State: s}, nil
}

func diffOnlySymlink(ctx context.Context, req infer.DiffRequest[SymlinkArgs, SymlinkState]) (p.DiffResponse, error) {
	old, wanted := req.State, req.Inputs
	replacement := ""
	if old.Path != wanted.Path {
		replacement = "path"
	}
	seed := symlinkSeed(wanted)
	found, err := observeSeed(ctx, seed)
	if err != nil {
		return p.DiffResponse{}, err
	}
	reportSeed(ctx, seed, found)
	return seedDiff(old.CreateOnly, wanted.CreateOnly, replacement, !found.present() || old.Target != wanted.Target)
}
