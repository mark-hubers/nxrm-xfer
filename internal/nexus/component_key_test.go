package nexus

import (
	"encoding/json"
	"testing"
)

// Neither tags.go nor staging.go had a single test before this file.
//
// They decode the same response shape under two different key names - "items"
// in one, "components" in the other - and one of them is very likely wrong.
// Nothing pinned either, and a wrong key does not fail loudly: json.Unmarshal
// ignores unknown fields, so it SUCCEEDS with an empty list and the caller
// reports "tagged 0 component(s)" after tagging four hundred.
//
// Both keys are read now, so the code is right whichever the server sends.

func TestAComponentListIsReadUnderEitherKey(t *testing.T) {
	const one = `{"name":"thing","group":"com.example","version":"1.2.3","repository":"r"}`

	for _, c := range []struct {
		name string
		body string
	}{
		{"items, as the tag endpoints spell it", `{"items":[` + one + `]}`},
		{"components, as the staging endpoint spells it", `{"components":[` + one + `]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var list componentList
			if err := json.Unmarshal([]byte(c.body), &list); err != nil {
				t.Fatal(err)
			}
			found, ok := list.found()
			if !ok {
				t.Fatal("the component list was not recognised")
			}
			if len(found) != 1 {
				t.Fatalf("got %d components, want 1", len(found))
			}
			// The fields have to survive too, or the count is right and the
			// report underneath it is blank.
			if found[0].Name != "thing" || found[0].Group != "com.example" {
				t.Errorf("the component did not decode: %+v", found[0])
			}
		})
	}
}

// The case that made this a silent bug rather than a loud one.
//
// A response under a name neither branch knows parses cleanly and yields
// nothing. Reporting that as zero components is a confident wrong answer, so it
// must be reported as an UNKNOWN count - the same answer an unparseable body
// already gets, and for the same reason.
func TestAnUnrecognisedShapeIsUnknownNotZero(t *testing.T) {
	var list componentList
	if err := json.Unmarshal(
		[]byte(`{"movedComponents":[{"name":"thing"}]}`), &list); err != nil {
		t.Fatal(err)
	}
	if _, ok := list.found(); ok {
		t.Error("an unrecognised shape was reported as a real component list")
	}
}

// A genuinely empty list is also reported as unknown rather than zero.
//
// Both callers only reach this after a preview that matched something, so an
// empty list here means the response was not understood - not that the filter
// came back empty. Saying "unknown" is the honest answer to both.
func TestAnEmptyListIsNotReportedAsZero(t *testing.T) {
	var list componentList
	if err := json.Unmarshal([]byte(`{"items":[]}`), &list); err != nil {
		t.Fatal(err)
	}
	if _, ok := list.found(); ok {
		t.Error("an empty list was reported as a real count")
	}
}

// The positive control: if BOTH keys somehow arrive, one of them still wins and
// the result is not empty. A guard that returns nothing on a valid input is not
// a guard.
func TestBothKeysPresentStillYieldsAList(t *testing.T) {
	var list componentList
	body := `{"items":[{"name":"a"}],"components":[{"name":"b"}]}`
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	found, ok := list.found()
	if !ok || len(found) != 1 {
		t.Fatalf("got %v (ok=%v), want one component", found, ok)
	}
}

// A raw component's name is already its full path, so the group is not put in
// front of it again. The raw case is the real one from a v1.2.0 promote
// preview, which printed the folder twice.
func TestCoordinates(t *testing.T) {
	cases := []struct {
		name string
		c    Component
		want string
	}{
		{"raw: name already holds the group",
			Component{Format: "raw", Group: "/team/tools/nexus/nxrm-xfer/v1.2.0",
				Name: "/team/tools/nexus/nxrm-xfer/v1.2.0/README.md"},
			"/team/tools/nexus/nxrm-xfer/v1.2.0/README.md"},
		{"maven: group and name are separate",
			Component{Format: "maven2", Group: "com.example", Name: "thing", Version: "1.2.3"},
			"com.example/thing:1.2.3"},
		{"no group",
			Component{Format: "docker", Name: "nginx", Version: "1.27"},
			"nginx:1.27"},
		{"a name that only shares the group's first letters keeps the prefix",
			Component{Format: "raw", Group: "/a/b", Name: "/a/bc/file"},
			"/a/b//a/bc/file"},
	}
	for _, tc := range cases {
		if got := tc.c.Coordinates(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
