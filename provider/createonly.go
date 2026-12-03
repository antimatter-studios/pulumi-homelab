package homelab

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
)

//go:embed createonly.py
var createOnlyProgram string

const createOnlyImportPrefix = "create-only:"

func createOnlyRead(id string, input, state *bool) bool {
	return deref(input) || deref(state) || strings.HasPrefix(id, createOnlyImportPrefix)
}

func keepCreateOnly(value *bool) error {
	if !deref(value) {
		return errors.New("createOnly cannot be turned off in place; keep the policy on this resource")
	}
	return nil
}

func onlyFlag() *bool {
	flag := true
	return &flag
}

type seedRequest struct {
	Path       string   `json:"path"`
	Kind       string   `json:"kind,omitempty"`
	Owner      string   `json:"owner,omitempty"`
	Group      string   `json:"group,omitempty"`
	Mode       string   `json:"mode,omitempty"`
	Target     string   `json:"target,omitempty"`
	Body       []byte   `json:"body,omitempty"`
	Parents    bool     `json:"parents,omitempty"`
	Publish    bool     `json:"publish,omitempty"`
	Digest     bool     `json:"digest,omitempty"`
	Launcher   bool     `json:"launcher,omitempty"`
	LinkTarget bool     `json:"link_target,omitempty"`
	URL        string   `json:"url,omitempty"`
	SHA256     string   `json:"sha256,omitempty"`
	Format     string   `json:"format,omitempty"`
	Strip      int      `json:"strip"`
	Binary     string   `json:"binary,omitempty"`
	Account    string   `json:"account,omitempty"`
	Home       string   `json:"home,omitempty"`
	Installer  string   `json:"installer,omitempty"`
	Alternates []string `json:"alternates,omitempty"`
}

type seedObservation struct {
	Kind       string  `json:"kind"`
	Mode       string  `json:"mode"`
	Owner      string  `json:"owner"`
	Group      string  `json:"group"`
	Digest     string  `json:"digest"`
	Target     *string `json:"target"`
	Blocked    string  `json:"blocked"`
	Created    bool    `json:"created"`
	Executable bool    `json:"executable"`
	Error      string  `json:"error"`
}

func (s seedObservation) present() bool { return s.Kind != "absent" }

func validSeedPath(target string) bool {
	return path.IsAbs(target) && path.Clean(target) == target && target != "/" && !strings.ContainsRune(target, 0)
}

func seedEntry(ctx context.Context, m *machine, req seedRequest) (seedObservation, error) {
	if !validSeedPath(req.Path) {
		return seedObservation{}, fmt.Errorf("createOnly requires an absolute, clean path, got %q", req.Path)
	}
	if !req.Publish {
		req.Body, req.URL, req.SHA256, req.Installer = nil, "", "", ""
	}
	body, err := json.Marshal(req)
	if err != nil {
		return seedObservation{}, err
	}
	// Isolate Python from the login account's environment and working directory.
	// Keep the declaration on stdin and never include raw subprocess output in errors.
	res, err := m.feedAsk(ctx, "python3 -I -c "+shellQuote(createOnlyProgram), body)
	if err != nil {
		return seedObservation{}, fmt.Errorf("createOnly %s: could not reach the Linux staging helper", req.Path)
	}
	if res.code != 0 {
		return seedObservation{}, fmt.Errorf("createOnly %s: Linux staging helper exited %d (requires Python 3.11 or newer)",
			req.Path, res.code)
	}
	var found seedObservation
	if err := json.Unmarshal([]byte(res.out), &found); err != nil {
		return seedObservation{}, fmt.Errorf("createOnly %s: invalid reply from the staging helper", req.Path)
	}
	if found.Error != "" {
		return seedObservation{}, fmt.Errorf("createOnly %s: %s", req.Path, found.Error)
	}
	if found.Kind == "" {
		return seedObservation{}, fmt.Errorf("createOnly %s: staging helper did not report a file type", req.Path)
	}
	if req.Publish && found.Blocked != "" {
		return seedObservation{}, fmt.Errorf("createOnly %s: parent %s is not a real directory", req.Path, found.Blocked)
	}
	return found, nil
}

func observeSeed(ctx context.Context, req seedRequest) (seedObservation, error) {
	m, err := machineFrom(ctx)
	if err != nil {
		return seedObservation{}, err
	}
	return seedEntry(ctx, m, req)
}

func retainedDifference(ctx context.Context, target, attribute string) {
	p.GetLogger(ctx).Warningf("createOnly %s: %s differs or could not be verified; retaining the existing entry", target, attribute)
}

func reportSeed(ctx context.Context, req seedRequest, found seedObservation) {
	switch {
	case found.Blocked != "":
		retainedDifference(ctx, req.Path, "parent directory type")
		return
	case !found.present():
		return
	case found.Kind == "alternate":
		retainedDifference(ctx, req.Path, "unit definition location")
		return
	case found.Kind != req.Kind && !(req.Kind == "archive" && found.Kind == "directory"):
		if req.Launcher && found.Kind == "file" && found.Target != nil {
			if *found.Target != req.Target {
				retainedDifference(ctx, req.Path, "launcher target")
			}
			return
		}
		retainedDifference(ctx, req.Path, "type")
		return
	}
	for _, attr := range []struct{ name, wanted, actual string }{
		{"mode", req.Mode, found.Mode}, {"owner", req.Owner, found.Owner}, {"group", req.Group, found.Group},
	} {
		if attr.wanted != "" && attr.wanted != attr.actual {
			retainedDifference(ctx, req.Path, attr.name)
		}
	}
	if req.Digest && !req.Launcher && found.Digest != digestOf(req.Body) {
		retainedDifference(ctx, req.Path, "content")
	}
	if req.LinkTarget && (found.Target == nil || *found.Target != req.Target) && !found.Created {
		retainedDifference(ctx, req.Path, "target")
	}
}

// A policy change and a replacement in the same step would let the engine
// delete the old resource under its legacy deletion policy.
func seedDiff(old, next *bool, replacement string, changed bool) (p.DiffResponse, error) {
	if err := keepCreateOnly(next); err != nil {
		return p.DiffResponse{}, err
	}
	if replacement != "" {
		if !deref(old) {
			return p.DiffResponse{}, errors.New("enable createOnly before changing the resource's identity")
		}
		return diffOf(false, false, replacement), nil
	}
	if !deref(old) {
		return p.DiffResponse{HasChanges: true, DetailedDiff: map[string]p.PropertyDiff{
			"createOnly": {Kind: p.Update},
		}}, nil
	}
	return p.DiffResponse{HasChanges: changed}, nil
}

func seedApply[O any](ctx context.Context, req seedRequest, id string, state O, preview bool) (infer.CreateResponse[O], error) {
	req.Publish = !preview
	found, err := observeSeed(ctx, req)
	if err != nil {
		return infer.CreateResponse[O]{}, err
	}
	if preview {
		reportSeed(ctx, req, found)
	}
	return infer.CreateResponse[O]{ID: id, Output: state}, nil
}
