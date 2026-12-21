// Package version reports which release this binary was built as.
//
// Two sources, in order. A release built through this repository's Makefile is
// handed its version on the linker command line. A release installed the way
// the README tells people to install it — `go install ...@v1.0.0` — is built by
// the toolchain itself, which never runs the Makefile, so the only version it
// knows is the module version the toolchain records in the binary's build
// info. Both paths have to spell one release the same way, or the tag, the
// CHANGELOG and `watchwhy version` disagree about what v1.0.0 is.
package version

import (
	"runtime/debug"
	"strings"
)

// Version is the release the Makefile injected:
//
//	-ldflags "-X github.com/atop0914/watchwhy/internal/version.Version=v1.0.0"
//
// Its default "dev" is the "nothing was injected" sentinel: a plain `go build`
// leaves it alone, and Resolve then asks the toolchain's own record instead.
var Version = Fallback

// Fallback is what a build with no version from either source reports. It is a
// word, not a number: a binary that cannot say which release it is must not
// invent one.
const Fallback = "dev"

// Resolve returns the version this binary reports.
func Resolve() string {
	recorded := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		recorded = info.Main.Version
	}
	return resolve(Version, recorded)
}

// resolve is Resolve with its two inputs supplied, because a test cannot set
// the toolchain's recorded module version. The order and the sentinels matter:
//   - An injected value other than "" and "dev" wins. It is what the Makefile
//     decided when it looked at the tag.
//   - Otherwise the recorded module version is used when it names something:
//     Go writes "(devel)" when there is no module version, and "v1.0.0" when
//     the binary came from `go install ...@v1.0.0`.
//   - Otherwise the answer is Fallback, never a guessed number.
//
// An injected "dev" deliberately falls through to the recorded version: at a
// tagged commit Go 1.24+ stamps the VCS tag into the main module version, so a
// binary built with the default sentinel still reports the release it was built
// from. That is also why a mutation that writes `dev` over an injected release
// survives at a tag; a test of the injection has to inject another number.
func resolve(injected, recorded string) string {
	if v := strings.TrimSpace(injected); injectedVersion(v) {
		return normalize(v)
	}
	if v := strings.TrimSpace(recorded); recordedVersion(v) {
		return normalize(v)
	}
	return Fallback
}

// injectedVersion reports whether a trimmed linker value is a version rather
// than the "nothing was injected" sentinel.
func injectedVersion(v string) bool { return v != "" && v != Fallback }

// recordedVersion reports whether the toolchain's main module version names a
// release. "(devel)" is the toolchain's own way of saying "no module version".
func recordedVersion(v string) bool {
	return v != "" && v != "(devel)" && v != Fallback
}

// normalize puts a version into the one spelling this program prints.
//
// Module versions and tags carry the leading "v"; a number injected without it
// ("1.0.0") must not produce a second name for the same release. A word like
// "9p" starts with a digit but is not a version and is left alone; a
// pseudo-version ("v0.0.0-2026...-abcdef") already has the prefix and is kept
// whole.
func normalize(v string) string {
	if v[0] >= '0' && v[0] <= '9' && strings.Contains(v, ".") {
		return "v" + v
	}
	return v
}
