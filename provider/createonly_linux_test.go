//go:build linux

package homelab

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/antimatter-studios/pulumi-homelab/provider/remote"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

type seedLocalRunner struct{}

func (seedLocalRunner) Run(ctx context.Context, command string, input []byte) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out, stderr.Bytes(), exit.ExitCode(), nil
	}
	return out, stderr.Bytes(), 0, err
}

func TestCreateOnlyEntryConflictsOnLinux(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "dir")
	link := filepath.Join(root, "dangling")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), link); err != nil {
		t.Fatal(err)
	}
	m := &machine{runner: seedLocalRunner{}, cfg: remote.Config{Escalation: "none"}}
	for _, req := range []seedRequest{
		{Path: directory, Kind: "directory", Mode: "0777", Owner: "nobody", Group: "nogroup", Publish: true},
		{Path: directory, Kind: "symlink", Target: "/other", Publish: true},
		{Path: link, Kind: "file", Body: []byte("would replace a dangling link"), Publish: true},
		{Path: link, Kind: "symlink", Target: "/other", LinkTarget: true, Publish: true},
	} {
		before := seedTestStat(t, req.Path)
		got, err := seedEntry(t.Context(), m, req)
		if err != nil || got.Created {
			t.Fatalf("seed over %s: %+v %v", req.Path, got, err)
		}
		if after := seedTestStat(t, req.Path); !reflect.DeepEqual(before.Sys(), after.Sys()) {
			t.Fatalf("existing %s metadata changed: %v vs %v", req.Path, before.Sys(), after.Sys())
		}
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(directory, alias); err != nil {
		t.Fatal(err)
	}
	forbidden := filepath.Join(alias, "child")
	_, err := seedEntry(t.Context(), m, seedRequest{Path: forbidden, Kind: "file", Body: []byte("data"), Publish: true})
	requireStepError(t, err, "is not a real directory")
	if _, err := os.Lstat(filepath.Join(directory, "child")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("followed the user's directory symlink: %v", err)
	}
}

func seedTestStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// The publisher refuses a directory that another user could swap, so the
// fixture needs a root-owned sticky parent. The GitHub runner's /tmp and home
// are mode 0777 without the sticky bit; /var/tmp and /dev/shm are not.
func createOnlyFixtureDir(t *testing.T) string {
	t.Helper()
	var tried []string
	for _, parent := range []string{"/var/tmp", "/dev/shm"} {
		info, err := os.Stat(parent)
		if err != nil {
			tried = append(tried, err.Error())
			continue
		}
		owner := info.Sys().(*syscall.Stat_t).Uid
		if owner != 0 || info.Mode()&os.ModeSticky == 0 {
			tried = append(tried, fmt.Sprintf("%s uid=%d mode=%v", parent, owner, info.Mode()))
			continue
		}
		dir, err := os.MkdirTemp(parent, "pulumi-create-only-test-")
		if err != nil {
			tried = append(tried, err.Error())
			continue
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
		return dir
	}
	t.Fatalf("no protected directory for the fixture: %v", tried)
	return ""
}

func TestCreateOnlySeedRemainsAfterRecordDeletion(t *testing.T) {
	t.Setenv("TMPDIR", createOnlyFixtureDir(t))
	runner, inputs, path := createOnlyFileTestServer(t)
	inputs = inputs.Set("owner", property.New(strconv.Itoa(os.Getuid()))).
		Set("group", property.New(strconv.Itoa(os.Getgid()))).Set("mode", property.New("0600"))
	s := configured(t, runner)
	created, err := s.Create(p.CreateRequest{Urn: fileURN, Properties: inputs})
	if err != nil {
		t.Fatal(err)
	}
	if mode := seedTestStat(t, path).Mode().Perm(); mode != 0600 {
		t.Fatalf("seed mode = %v", mode)
	}
	if err := s.Delete(p.DeleteRequest{Urn: fileURN, ID: path, Properties: created.Properties}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "declared-secret\n" {
		t.Fatalf("delete removed a provider-created seed: %v", err)
	}
}

func testArchive(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	zipper := gzip.NewWriter(&data)
	tarball := tar.NewWriter(zipper)
	body := []byte("#!/bin/sh\nexit 0\n")
	if err := tarball.WriteHeader(&tar.Header{Name: "release/tool", Mode: 0755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarball.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipper.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestCreateOnlyArchiveAtomicPublicationOnLinux(t *testing.T) {
	m := &machine{runner: seedLocalRunner{}, cfg: remote.Config{Escalation: "none"}}
	payload := testArchive(t)
	prefix := filepath.Join(createOnlyFixtureDir(t), "install")
	entered, proceed := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-proceed:
			_, _ = w.Write(payload)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	req := seedRequest{Path: prefix, Kind: "archive", Binary: "tool", Format: "tar.gz", Strip: 1,
		Owner: strconv.Itoa(os.Getuid()), Group: strconv.Itoa(os.Getgid()), SHA256: digestOf(payload),
		URL: server.URL, Publish: true}
	type publication struct {
		seedObservation
		error
	}
	finished := make(chan publication, 1)
	go func() {
		got, err := seedEntry(ctx, m, req)
		finished <- publication{got, err}
	}()
	select {
	case <-entered:
	case result := <-finished:
		t.Fatalf("never staged the archive: %v (observation: %+v)", result.error, result.seedObservation)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := os.Mkdir(prefix, 0711); err != nil {
		close(proceed)
		t.Fatal(err)
	}
	personal := filepath.Join(prefix, "tool")
	if err := os.WriteFile(personal, []byte("personal"), 0600); err != nil {
		close(proceed)
		t.Fatal(err)
	}
	before := seedTestStat(t, prefix)
	close(proceed)
	result := <-finished
	if result.error != nil || result.Created || result.Kind != "directory" {
		t.Fatalf("overlapping archive creation: %v (observation: %+v)", result.error, result.seedObservation)
	}
	after := seedTestStat(t, prefix)
	if !reflect.DeepEqual(before.Sys(), after.Sys()) {
		t.Fatalf("the archive changed the winning directory: %v vs %v", before.Sys(), after.Sys())
	}
	if body, err := os.ReadFile(personal); err != nil || string(body) != "personal" {
		t.Fatal("the archive replaced the winning file")
	}

	fresh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(payload) }))
	t.Cleanup(fresh.Close)
	req.Path, req.URL = filepath.Join(filepath.Dir(prefix), "fresh"), fresh.URL
	got, err := seedEntry(ctx, m, req)
	if err != nil || !got.Created || seedTestStat(t, filepath.Join(req.Path, "tool")).Mode().Perm() != 0755 {
		t.Fatalf("fresh archive: %+v %v", got, err)
	}
}
