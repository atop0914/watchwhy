package env

import (
	"errors"
	"strings"
	"testing"
)

func TestJudgeMountComparesTheTwoInodes(t *testing.T) {
	equal := JudgeMount(4026532221, nil, 4026532221, nil)
	if equal.State != Same {
		t.Fatalf("equal inodes judged %q, want %q", equal.State, Same)
	}
	if equal.SelfIno != 4026532221 || equal.Pid1Ino != 4026532221 {
		t.Fatalf("equal inodes were not kept with the answer: %+v", equal)
	}
	other := JudgeMount(4026532222, nil, 4026532221, nil)
	if other.State != Different {
		t.Fatalf("different inodes judged %q, want %q", other.State, Different)
	}
	if other.SelfIno == other.Pid1Ino {
		t.Fatalf("a different answer lost the two distinct inodes: %+v", other)
	}
}

// TestJudgeMountUnreadableIsUnknownNotSame: a failed stat returns a zero that
// would compare equal to the other zero. That equality is the dangerous
// direction — it would claim a shared mount namespace nobody observed.
func TestJudgeMountUnreadableIsUnknownNotSame(t *testing.T) {
	cases := []struct {
		name             string
		selfErr, pid1Err error
		wantParts        []string
	}{
		{"self unreadable", errors.New("self ns: permission denied"), nil, []string{"self ns"}},
		{"pid1 unreadable", nil, errors.New("pid1 ns: no such file"), []string{"pid1 ns"}},
		{"both unreadable", errors.New("first"), errors.New("second"), []string{"first", "second"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := JudgeMount(0, tc.selfErr, 0, tc.pid1Err)
			if got.State != MountUnknown {
				t.Fatalf("unreadable stat judged %q, want %q", got.State, MountUnknown)
			}
			if got.Problem == "" {
				t.Fatal("unknown is missing the reason a reader needs")
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(got.Problem, part) {
					t.Fatalf("problem %q does not name %q", got.Problem, part)
				}
			}
		})
	}
}

func TestJudgeUIDMapTrivialOnlyForTheFullIdentityMapping(t *testing.T) {
	got := JudgeUIDMap("         0          0 4294967295\n", nil)
	if got.State != Trivial {
		t.Fatalf("kernel's host mapping judged %q, want %q", got.State, Trivial)
	}
	if got.Mapping != "0 0 4294967295" {
		t.Fatalf("mapping normalised to %q", got.Mapping)
	}
	for _, raw := range []string{
		"0 1000 1\n",        // one id remapped
		"0 0 4294967294\n",  // one short of the full range
		"1 0 4294967295\n",  // shifted inside id
		"0 0 1\n0 1 1000\n", // multiple ranges
	} {
		got := JudgeUIDMap(raw, nil)
		if got.State != NonTrivial {
			t.Fatalf("mapping %q judged %q, want %q", raw, got.State, NonTrivial)
		}
		if got.Mapping == "" {
			t.Fatalf("mapping %q lost its display text", raw)
		}
		if strings.Contains(got.Mapping, "\n") {
			t.Fatalf("mapping %q kept a newline and would break the report's line structure", raw)
		}
	}
}

func TestJudgeUIDMapUnreadableOrMalformedIsUnknown(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		err   error
		wantP string
	}{
		{"read error", "", errors.New("open uid_map: permission denied"), "uid_map"},
		{"empty", " \n\t\n", nil, "empty"},
		{"two fields", "0 0\n", nil, "2 fields"},
		{"not a number", "0 x 1\n", nil, "not a number"},
		{"negative", "0 -1 1\n", nil, "not a number"},
		{"zero length", "0 0 0\n", nil, "zero ids"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := JudgeUIDMap(tc.raw, tc.err)
			if got.State != UserNSUnknown {
				t.Fatalf("%s judged %q, want %q", tc.name, got.State, UserNSUnknown)
			}
			if got.Mapping != "" {
				t.Fatalf("unknown carries a mapping %q that a renderer could print as a fact", got.Mapping)
			}
			if !strings.Contains(got.Problem, tc.wantP) {
				t.Fatalf("problem %q does not mention %q", got.Problem, tc.wantP)
			}
		})
	}
}
