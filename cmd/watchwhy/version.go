package main

import (
	"fmt"
	"io"

	"github.com/atop0914/watchwhy/internal/version"
)

// isVersionRequest reports whether the whole command line is the one
// positional word this command accepts. It has to be the entire argument list:
// `watchwhy version extra` is a second question (or a typo) and stays a usage
// error, and `watchwhy -json version` is a flag followed by an unexpected
// argument, not a version request — a script must never get a version line for
// a command that asked about something else.
func isVersionRequest(args []string) bool {
	return len(args) == 1 && args[0] == "version"
}

// runVersion prints the one line that says which release this binary is. The
// tool's name is in the line because the line is often quoted alone in a bug
// report: "v1.0.0" does not say which program printed it.
func runVersion(stdout, stderr io.Writer) int {
	if _, err := fmt.Fprintf(stdout, "watchwhy %s\n", version.Resolve()); err != nil {
		say(stderr, "watchwhy: write version: %v\n", err)
		return exitIncomplete
	}
	return exitOK
}
