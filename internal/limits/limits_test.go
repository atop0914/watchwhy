package limits

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
	}
	return dir
}

func TestReadTakesTheNumbersTheKernelPrintfPrints(t *testing.T) {
	dir := fixture(t, map[string]string{
		"max_user_watches":   "1048576\n",
		"max_user_instances": "8192\n",
		"max_queued_events":  "16384\n",
	})
	got := Read(dir)
	if !got.AllKnown() {
		t.Fatalf("AllKnown = false, problems = %v", got.Problems())
	}
	if got.Watch.Number != 1048576 || got.Inst.Number != 8192 || got.Queue.Number != 16384 {
		t.Fatalf("read %d/%d/%d, want 1048576/8192/16384", got.Watch.Number, got.Inst.Number, got.Queue.Number)
	}
	// The names travel with the values: a report that prints "8192" next to the
	// wrong label is worse than one that prints nothing.
	if got.Watch.Name != MaxUserWatches || got.Inst.Name != MaxUserInstances || got.Queue.Name != MaxQueuedEvents {
		t.Fatalf("names not attached: %q %q %q", got.Watch.Name, got.Inst.Name, got.Queue.Name)
	}
}

func TestMissingLimitIsUnknownAndNotZero(t *testing.T) {
	dir := fixture(t, map[string]string{
		"max_user_watches": "65536\n",
	})
	got := Read(dir)
	if got.Watch.Number != 65536 || !got.Watch.Known {
		t.Fatalf("watches = %+v, want known 65536", got.Watch)
	}
	for _, v := range []Value{got.Inst, got.Queue} {
		if v.Known {
			t.Fatalf("%s reported as known", v.Name)
		}
		if v.Number != 0 {
			t.Fatalf("%s carries %d while unknown; unknown must not carry a number", v.Name, v.Number)
		}
		if v.Problem == "" {
			t.Fatalf("%s unknown without a reason", v.Name)
		}
	}
	if got.AllKnown() {
		t.Fatal("AllKnown = true with two limits missing")
	}
	problems := got.Problems()
	if len(problems) != 2 {
		t.Fatalf("Problems() = %v, want 2 entries", problems)
	}
	// Stable order: watches, instances, queue. A report whose caveat order
	// changes between runs cannot be diffed.
	if !strings.Contains(problems[0], string(MaxUserInstances)) || !strings.Contains(problems[1], string(MaxQueuedEvents)) {
		t.Fatalf("Problems() order = %v, want instances then queue", problems)
	}
}

func TestUnreadableLimitSaysWhy(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"empty", "", "empty"},
		{"not a number", "lots\n", "not a number"},
		{"negative", "-1\n", "negative"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := fixture(t, map[string]string{"max_user_watches": tc.body})
			got := Read(dir).Watch
			if got.Known {
				t.Fatalf("%q was accepted as a limit", tc.body)
			}
			if !strings.Contains(got.Problem, tc.want) {
				t.Fatalf("problem = %q, want it to mention %q", got.Problem, tc.want)
			}
			// The path must be in the message: the whole point of a diagnostic
			// tool is telling the operator which file to look at.
			if !strings.Contains(got.Problem, "max_user_watches") {
				t.Fatalf("problem = %q, want it to name the file", got.Problem)
			}
		})
	}
}

func TestStringNeverRendersUnknownAsANumber(t *testing.T) {
	if got := (Value{Name: MaxUserWatches, Number: 42, Known: true}).String(); got != "42" {
		t.Fatalf("known value rendered as %q", got)
	}
	got := (Value{Name: MaxUserWatches, Problem: "nope"}).String()
	if strings.Contains(got, "0") || !strings.HasPrefix(got, "unknown") {
		t.Fatalf("unknown value rendered as %q", got)
	}
}

// TestRealLimitsAreReadable is the one test that leaves the fixture behind: it
// asks the running kernel. If this fails, the tool has nothing to say on this
// machine and every other test is testing arithmetic against a friendly fixture.
func TestRealLimitsAreReadable(t *testing.T) {
	if _, err := os.Stat(DefaultDir); err != nil {
		t.Skipf("no %s here: %v", DefaultDir, err)
	}
	got := Read(DefaultDir)
	if !got.AllKnown() {
		t.Fatalf("cannot read the real limits: %v", got.Problems())
	}
	if got.Watch.Number <= 0 || got.Inst.Number <= 0 || got.Queue.Number <= 0 {
		t.Fatalf("real limits are not positive: %d/%d/%d", got.Watch.Number, got.Inst.Number, got.Queue.Number)
	}
}
