//go:build linux

package main

import (
	"strings"
	"testing"

	"github.com/atop0914/watchwhy/internal/version"
)

// The version line names both the tool and the release. A bare "v1.0.0" in a
// bug report does not say which program printed it, and this subcommand has no
// other output to supply that.
func TestVersionSubcommandPrintsToolAndVersion(t *testing.T) {
	old := version.Version
	version.Version = "v9.8.7"
	t.Cleanup(func() { version.Version = old })

	var out, errOut strings.Builder
	if code := run([]string{"version"}, &out, &errOut); code != exitOK {
		t.Fatalf("watchwhy version exit %d, want %d (stderr %q)", code, exitOK, errOut.String())
	}
	if got, want := out.String(), "watchwhy v9.8.7\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr should be empty, got %q", errOut.String())
	}
}

// The word is the entire argument list. A second word is a malformed command:
// exit 2, nothing on stdout, and a message naming what was unexpected.
func TestVersionSubcommandRejectsExtraArguments(t *testing.T) {
	for _, args := range [][]string{
		{"version", "extra"},
		{"version", "-json"},
		{"-json", "version"},
		{"-version"},
	} {
		var out, errOut strings.Builder
		code := run(args, &out, &errOut)
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d", args, code, exitUsage)
		}
		if out.Len() != 0 {
			t.Fatalf("%v: wrote to stdout on a usage error: %q", args, out.String())
		}
		if errOut.Len() == 0 {
			t.Fatalf("%v: usage error with an empty message", args)
		}
	}
}

// A closed pipe is not a finished answer: a failed write must exit 3 and say
// so, never exit 0 with a truncated version line.
func TestVersionWriteFailureExitsThree(t *testing.T) {
	var errOut strings.Builder
	code := run([]string{"version"}, &cutWriter{}, &errOut)
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d", code, exitIncomplete)
	}
	if !strings.Contains(errOut.String(), "write version") {
		t.Fatalf("stderr does not name the failed write: %q", errOut.String())
	}
}

// The injected version is read through the one resolver, so the subcommand
// cannot grow a second opinion about what version this is: an injected bare
// number is normalised on the way out, like the recorded module version is.
func TestVersionSubcommandNormalisesTheInjectedVersion(t *testing.T) {
	old := version.Version
	version.Version = "1.2.3"
	t.Cleanup(func() { version.Version = old })

	var out, errOut strings.Builder
	if code := run([]string{"version"}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d, want %d (stderr %q)", code, exitOK, errOut.String())
	}
	if got, want := out.String(), "watchwhy v1.2.3\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}
