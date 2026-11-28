package homelab

import (
	"fmt"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"

	"github.com/antimatter-studios/pulumi-homelab/provider/remote/remotetest"
)

// A pool with a named owner and group, named access entries and default entries: what an import
// reads, on a machine that grants all of it.
const poolOwned = "# file: mnt/pool\n# owner: svc\n# group: storage\n" +
	"user::rwx\nuser:svc:rwx\ngroup::r-x\ngroup:other:rwx\nmask::rwx\nother::r-x\n" +
	"default:user::rwx\ndefault:user:svc:rwx\ndefault:group::r-x\ndefault:mask::rwx\ndefault:other::---\n"

// importThenCreate reads the path as an import by the given id, with the given inputs (none: by id
// alone), then creates what the import declared on the same machine, and fails on any difference
// in state.
func importThenCreate(t *testing.T, id, getfacl string, given property.Map) (imported, created property.Map, inputs property.Map) {
	t.Helper()
	fake := remotetest.New().On(poolRead, remotetest.Reply{Stdout: getfacl})
	s := configured(t, fake)
	read, err := s.Read(p.ReadRequest{ID: id, Urn: aclURN, Inputs: given})
	if err != nil || read.ID != "/mnt/pool" {
		t.Fatalf("import: %+v %v", read, err)
	}
	made, err := s.Create(p.CreateRequest{Urn: aclURN, Properties: read.Inputs})
	if err != nil {
		t.Fatalf("create of the imported inputs %v: %v\n%v", read.Inputs, err, fake.Commands())
	}
	if made.ID != read.ID {
		t.Errorf("create's id %q, import's %q", made.ID, read.ID)
	}
	// the machine already has everything: a create of what is there changes nothing
	for _, c := range fake.Commands() {
		if c != poolRead {
			t.Errorf("the create ran %q on a machine that already had it", c)
		}
	}
	if !read.Properties.Equals(made.Properties) {
		t.Errorf("import and create differ (#161):\nimport %v\ncreate %v", read.Properties, made.Properties)
	}
	diff, err := s.Diff(p.DiffRequest{ID: "/mnt/pool", Urn: aclURN, State: read.Properties, Inputs: read.Inputs})
	if err != nil || diff.HasChanges {
		t.Errorf("the import diffs against its own inputs: %+v %v", diff, err)
	}
	// a refresh reads the import back as it is
	refreshed, err := s.Read(p.ReadRequest{ID: "/mnt/pool", Urn: aclURN, Properties: read.Properties, Inputs: read.Inputs})
	if err != nil || !refreshed.Properties.Equals(read.Properties) {
		t.Errorf("a refresh changed the import: %v %v", refreshed.Properties, err)
	}
	return read.Properties, made.Properties, read.Inputs
}

// An import by id with #* declares what getfacl lists, and writes the state a create of that writes.
func TestPosixAclImportByIDEqualsCreate(t *testing.T) {
	state, _, inputs := importThenCreate(t, "/mnt/pool#*", poolOwned, property.Map{})
	if got := inputs.Get("owner"); got.AsString() != "svc" {
		t.Errorf("owner input %v", got)
	}
	if got := inputs.Get("group"); got.AsString() != "storage" {
		t.Errorf("group input %v", got)
	}
	// the named access entries, not the owning ones, which are the mode
	if n := inputs.Get("entries").AsArray().Len(); n != 2 {
		t.Errorf("entries input %v", inputs.Get("entries"))
	}
	// every default entry but the mask
	if n := inputs.Get("defaultEntries").AsArray().Len(); n != 4 {
		t.Errorf("defaultEntries input %v", inputs.Get("defaultEntries"))
	}
	// getfacl cannot say exact, so the import leaves it at its default, which removes nothing
	if has(inputs, "exact") || has(state, "exact") || has(state, "extra") {
		t.Errorf("exact in %v / %v", inputs, state)
	}
	if got := state.Get("actual").AsArray().Len(); got != 2 {
		t.Errorf("actual %v, want one per declared entry", state.Get("actual"))
	}
	if !strings.Contains(fmt.Sprint(state.Get("actual")), "effective:{<nil> [] rwx}") {
		t.Errorf("actual lost the effective permissions: %v", state.Get("actual"))
	}
}

// An owner or group getfacl can only give as a number cannot be declared, so it is left out of
// both, as a create without it leaves it out; and a path with no ACL beyond its mode imports empty.
func TestPosixAclImportByIDNumericOwner(t *testing.T) {
	state, _, inputs := importThenCreate(t, "/mnt/pool#*", "# file: mnt/pool\n# owner: 1005\n# group: 1006\n"+bareGetfacl, property.Map{})
	for _, k := range []string{"owner", "group"} {
		if has(inputs, k) || has(state, k) {
			t.Errorf("%s in %v / %v", k, inputs, state)
		}
	}
	if state.Get("entries").AsArray().Len() != 0 || state.Get("defaultEntries").AsArray().Len() != 0 {
		t.Errorf("state %v", state)
	}
}

// An import with the program's declaration (the import resource option) is a create of that
// declaration too, exact or not.
func TestPosixAclImportWithDeclarationEqualsCreate(t *testing.T) {
	for _, exact := range []bool{true, false} {
		t.Run(map[bool]string{true: "exact", false: "not exact"}[exact], func(t *testing.T) {
			declared := property.NewMap(map[string]property.Value{
				"path": property.New("/mnt/pool"), "owner": property.New("svc"), "group": property.New("storage"),
				"exact": property.New(exact),
				"entries": entriesValue([3]string{"user", "svc", "7"}, [3]string{"group", "other", "rwx"},
					[3]string{"other", "", "r-x"}),
				"defaultEntries": entriesValue([3]string{"user", "svc", "rwx"}, [3]string{"user", "", "rwx"},
					[3]string{"group", "", "5"}, [3]string{"other", "", "---"}),
			})
			state, _, _ := importThenCreate(t, "/mnt/pool", poolOwned, declared)
			if exact {
				if !state.Get("exact").AsBool() || state.Get("extra").AsArray().Len() != 0 || state.Get("defaultExtra").AsArray().Len() != 0 {
					t.Errorf("exact state %v", state)
				}
			} else if has(state, "exact") || has(state, "extra") {
				t.Errorf("not exact state %v", state)
			}
		})
	}
}

func has(m property.Map, k string) bool {
	_, ok := m.GetOk(k)
	return ok
}

// An entry the mask holds back is imported as what it asks for, and so is drift, as it would be
// for the same declaration created: a create of it would widen the mask.
func TestPosixAclImportByIDMaskedEntryIsDrift(t *testing.T) {
	masked := strings.Replace(strings.Replace(poolOwned, "group:other:rwx\n", "group:other:rwx\t#effective:r-x\n", 1), "mask::rwx\n", "mask::r-x\n", 1)
	s := configured(t, remotetest.New().On(poolRead, remotetest.Reply{Stdout: masked}))
	read, err := s.Read(p.ReadRequest{ID: "/mnt/pool#*", Urn: aclURN})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fmt.Sprint(read.Properties.Get("actual")), "effective:{<nil> [] r-x}") {
		t.Errorf("actual lost the effective permissions: %v", read.Properties.Get("actual"))
	}
	diff, err := s.Diff(p.DiffRequest{ID: "/mnt/pool", Urn: aclURN, State: read.Properties, Inputs: read.Inputs})
	if err != nil || diff.DetailedDiff["entries"].Kind != p.Update || len(diff.DetailedDiff) != 1 {
		t.Fatalf("masked entry: %+v %v", diff, err)
	}
}

// The import resource option: Pulumi reads the import by the bare path alone, with no inputs
// (the engine's ImportStep passes only the id), then updates to the program's declaration. The
// import owns no entries, so that update only adds: a declaration of one named entry on a path
// with three leaves the other two, as a create of the same declaration would.
func TestPosixAclImportThenUpdateKeepsUndeclaredEntries(t *testing.T) {
	onPath := "# file: mnt/pool\n# owner: root\n# group: storage\n" +
		"user::rwx\nuser:svc:rwx\nuser:backup:r-x\ngroup::r-x\ngroup:media:rwx\nmask::rwx\nother::r-x\n"
	fake := remotetest.New().On(poolRead, remotetest.Reply{Stdout: onPath})
	s := configured(t, fake)
	read, err := s.Read(p.ReadRequest{ID: "/mnt/pool", Urn: aclURN})
	if err != nil || read.ID != "/mnt/pool" {
		t.Fatalf("import: %+v %v", read, err)
	}
	if n := read.Properties.Get("entries").AsArray().Len(); n != 0 {
		t.Fatalf("a bare-path import owns %d entries, want none", n)
	}
	declared := property.NewMap(map[string]property.Value{
		"path": property.New("/mnt/pool"), "entries": entriesValue([3]string{"user", "svc", "rwx"}),
	})
	updated, err := s.Update(p.UpdateRequest{ID: read.ID, Urn: aclURN, State: read.Properties, OldInputs: read.Inputs, Inputs: declared})
	if err != nil {
		t.Fatalf("update: %v\n%v", err, fake.Commands())
	}
	for _, c := range fake.Commands() {
		if c != poolRead {
			t.Errorf("the update ran %q: user:backup and group:media are not this resource's", c)
		}
	}
	created, err := configured(t, remotetest.New().On(poolRead, remotetest.Reply{Stdout: onPath})).
		Create(p.CreateRequest{Urn: aclURN, Properties: declared})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Properties.Equals(created.Properties) {
		t.Errorf("import then update %v, create %v", updated.Properties, created.Properties)
	}
}

// The id names the entries to own: a list owns exactly those, an entry the path lacks is an error,
// and a mask cannot be named.
func TestPosixAclImportIDListsEntries(t *testing.T) {
	state, _, inputs := importThenCreate(t, "/mnt/pool#group:other,default:user:svc", poolOwned, property.Map{})
	if fmt.Sprint(inputs.Get("entries")) != fmt.Sprint(entriesValue([3]string{"group", "other", "rwx"})) ||
		fmt.Sprint(inputs.Get("defaultEntries")) != fmt.Sprint(entriesValue([3]string{"user", "svc", "rwx"})) {
		t.Errorf("inputs %v", inputs)
	}
	if state.Get("actual").AsArray().Len() != 1 || state.Get("defaultActual").AsArray().Len() != 1 {
		t.Errorf("state %v", state)
	}
	// a path with a # in it: a trailing # owns nothing
	if path, owned, err := parseAclImportID("/srv/a#b#"); err != nil || path != "/srv/a#b" || owned.all || owned.listed != nil {
		t.Errorf("trailing #: %q %+v %v", path, owned, err)
	}
	s := configured(t, remotetest.New().On(poolRead, remotetest.Reply{Stdout: poolOwned}))
	for id, want := range map[string]string{
		"/mnt/pool#user:nobody": "has no such entry",
		"/mnt/pool#mask:":       "is not an entry",
		"/mnt/pool#other:svc":   "no name",
	} {
		if _, err := s.Read(p.ReadRequest{ID: id, Urn: aclURN}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", id, err)
		}
	}
}
