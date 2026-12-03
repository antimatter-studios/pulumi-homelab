package homelab

import (
	"context"
	"fmt"
	"strings"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

func archiveSeed(w resolvedArchive) seedRequest {
	return seedRequest{Path: w.Prefix, Kind: "archive", Owner: w.Owner, Group: w.Group, Parents: true,
		URL: w.URL, SHA256: w.Sha256, Format: string(w.Format), Strip: w.Strip,
		Binary: strings.TrimPrefix(archiveBinaryAtPrefix(w), w.Prefix+"/")}
}

func archiveBinaryAtPrefix(w resolvedArchive) string {
	if w.Link != "" && strings.HasPrefix(w.Binary, w.Link+"/") {
		return w.Prefix + strings.TrimPrefix(w.Binary, w.Link)
	}
	return w.Binary
}

func archiveLinkSeed(w resolvedArchive) seedRequest {
	return seedRequest{Path: w.Link, Kind: "symlink", Owner: w.Owner, Group: w.Group,
		Parents: true, Target: w.Prefix, LinkTarget: true}
}

func inspectSeedArchive(ctx context.Context, w resolvedArchive, preview bool) (probe, bool, error) {
	seed := archiveSeed(w)
	seed.Publish = !preview
	found, err := observeSeed(ctx, seed)
	if err != nil {
		return probe{}, false, err
	}
	linkOK := w.Link == ""
	if preview {
		reportSeed(ctx, seed, found)
	}
	if w.Link != "" && (preview || found.Kind == "directory") {
		link := archiveLinkSeed(w)
		link.Publish = !preview
		entry, err := observeSeed(ctx, link)
		if err != nil {
			return probe{}, false, err
		}
		if preview {
			reportSeed(ctx, link, entry)
		}
		linkOK = entry.present()
	}
	if found.Kind == "directory" && w.Binary != "" {
		// Look under the real prefix. The link can point elsewhere or be
		// deliberately preserved, and a probe must never run the binary.
		binary := archiveBinaryAtPrefix(w)
		entry, err := observeSeed(ctx, seedRequest{Path: binary})
		if err != nil {
			return probe{}, false, err
		}
		if !(entry.Kind == "file" && entry.Executable) && entry.Kind != "symlink" {
			if found.Created {
				return probe{}, false, fmt.Errorf("createOnly %s: archive is missing the declared binary %s", w.Prefix, binary)
			}
			if preview {
				retainedDifference(ctx, binary, "binary presence or type")
			}
		}
	}
	return probe{Installed: found.present(), Owner: w.Owner, Group: w.Group}, linkOK, nil
}

func createOnlyArchive(ctx context.Context, a ArchiveArgs, preview bool) (infer.CreateResponse[ArchiveState], error) {
	w, err := resolveArchiveArgs(a)
	if err != nil {
		return infer.CreateResponse[ArchiveState]{}, err
	}
	seen, _, err := inspectSeedArchive(ctx, w, preview)
	if err != nil {
		return infer.CreateResponse[ArchiveState]{}, err
	}
	s := w.state(seen)
	s.CreateOnly = onlyFlag()
	return infer.CreateResponse[ArchiveState]{ID: a.Name, Output: s}, nil
}

func readOnlyArchive(ctx context.Context, req infer.ReadRequest[ArchiveArgs, ArchiveState]) (infer.ReadResponse[ArchiveArgs, ArchiveState], error) {
	id := strings.TrimPrefix(req.ID, createOnlyImportPrefix)
	a, s := req.Inputs, req.State
	if s.Prefix == "" && a.Prefix == "" {
		name, fields, ok := strings.Cut(id, "@")
		prefix, link, _ := strings.Cut(fields, "@")
		if !ok || name == "" || prefix == "" {
			return infer.ReadResponse[ArchiveArgs, ArchiveState]{}, fmt.Errorf("archive import ID must be name@prefix or name@prefix@link")
		}
		id, a.Name, a.Prefix = name, name, prefix
		if link != "" {
			a.Link = &link
		}
	}
	prefix := s.Prefix
	if prefix == "" {
		prefix = a.Prefix
	}
	found, err := observeSeed(ctx, seedRequest{Path: prefix})
	if err != nil || !found.present() {
		return infer.ReadResponse[ArchiveArgs, ArchiveState]{}, err
	}
	if s.Prefix == "" {
		s = ArchiveState{Name: id, Prefix: prefix, Link: a.Link, Owner: found.Owner, Group: found.Group}
		if a.Owner == nil && found.Owner != "" {
			a.Owner = &found.Owner
		}
		if a.Group == nil && found.Group != "" {
			a.Group = &found.Group
		}
	}
	a.CreateOnly, s.CreateOnly = onlyFlag(), onlyFlag()
	s.CreatedTree, s.Installed = nil, true
	return infer.ReadResponse[ArchiveArgs, ArchiveState]{ID: id, Inputs: a, State: s}, nil
}

func diffOnlyArchive(ctx context.Context, req infer.DiffRequest[ArchiveArgs, ArchiveState]) (p.DiffResponse, error) {
	wanted, err := resolveArchiveArgs(req.Inputs)
	if err != nil {
		return p.DiffResponse{}, err
	}
	old := req.State
	replacement := ""
	if old.Prefix != wanted.Prefix {
		replacement = "prefix"
	} else if old.Name != wanted.Name {
		replacement = "name"
	}
	seen, linkOK, err := inspectSeedArchive(ctx, wanted, true)
	if err != nil {
		return p.DiffResponse{}, err
	}
	source := old.source()
	if seen.Installed && source.Prefix == wanted.Prefix {
		for _, change := range []struct {
			attr string
			diff bool
		}{
			{"url", old.URL != nil && source.URL != wanted.URL},
			{"sha256", old.Sha256 != nil && source.Sha256 != wanted.Sha256},
			{"strip", old.Strip != nil && source.Strip != wanted.Strip},
			{"format", old.Format != nil && source.Format != wanted.Format},
		} {
			if change.diff {
				retainedDifference(ctx, wanted.Prefix, change.attr)
			}
		}
	}
	return seedDiff(old.CreateOnly, req.Inputs.CreateOnly, replacement,
		!seen.Installed || !linkOK || old.URL == nil || source != wanted.archiveSource ||
			deref(old.Binary) != wanted.Binary || old.Owner != wanted.Owner || old.Group != wanted.Group ||
			deref(old.HealthCommand) != wanted.HealthCommand || old.VersionCommand != wanted.VersionCommand ||
			deref(old.VersionPattern) != wanted.VersionPattern)
}
