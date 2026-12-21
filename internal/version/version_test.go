package version

import "testing"

// One spelling per release. Two spellings of one release is not cosmetic: the
// tag, the CHANGELOG and `watchwhy version` have to agree on which string
// names v1.0.0.
func TestNormalizeVersion(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"a tagged version keeps its prefix", "v1.0.0", "v1.0.0"},
		{"a bare number is given the prefix", "1.0.0", "v1.0.0"},
		{"a two-part number too", "1.0", "v1.0"},
		{"a pseudo-version is left alone", "v0.0.0-20261220120000-82b8864c5adb", "v0.0.0-20261220120000-82b8864c5adb"},
		{"a digit-leading word is not a version", "9p", "9p"},
		{"a word is not a version", "dev", "dev"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := normalize(c.in); got != c.want {
				t.Fatalf("normalize(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// The two sources answer at different moments: the Makefile when a release is
// built, the toolchain when a user installs a tag. They must land on one
// string, and when both exist the injected one (the Makefile looked at the
// actual tag) wins.
func TestResolveOrderAndSentinels(t *testing.T) {
	cases := []struct {
		name, injected, recorded, want string
	}{
		{"the injected version wins over the recorded one", "v2.3.4", "v1.0.0", "v2.3.4"},
		{"injected without prefix is normalised", "1.0.0", "", "v1.0.0"},
		{"empty injection falls back to the recorded module version", "", "v1.0.0", "v1.0.0"},
		{"the dev sentinel falls back to the recorded module version", "dev", "v1.0.0", "v1.0.0"},
		{"surrounding whitespace is trimmed before the sentinel check", "  dev\n", "v1.0.0", "v1.0.0"},
		{"a recorded release without prefix is normalised", "", "1.0.0", "v1.0.0"},
		{"a recorded pseudo-version is kept whole", "", "v0.0.0-20261220120000-82b8864c5adb", "v0.0.0-20261220120000-82b8864c5adb"},
		{"dev and (devel) leave nothing to report", "dev", "(devel)", "dev"},
		{"nothing injected and nothing recorded", "", "", "dev"},
		{"whitespace is not a version", "  ", "  ", "dev"},
		{"a non-version word injected without prefix is kept as written", "9p", "", "9p"},
		{"the injected version wins even when the recorded one is different", "v1.0.1", "v1.0.0", "v1.0.1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolve(c.injected, c.recorded); got != c.want {
				t.Fatalf("resolve(%q, %q) = %q, want %q", c.injected, c.recorded, got, c.want)
			}
		})
	}
}

// Resolve reads the package Variable the linker writes. Swapping it is the only
// way a test can take the Makefile's place.
func TestResolveUsesTheSwappedInjectedVersion(t *testing.T) {
	old := Version
	Version = "v7.8.9"
	t.Cleanup(func() { Version = old })
	if got := Resolve(); got != "v7.8.9" {
		t.Fatalf("Resolve() = %q, want v7.8.9", got)
	}
}

// The fallback is a word, not a number: a binary that cannot say which
// release it is must not invent one.
func TestFallbackIsNotANumber(t *testing.T) {
	if Fallback == "v1.0.0" || normalize(Fallback) == "v1.0.0" {
		t.Fatalf("Fallback %q looks like a release number", Fallback)
	}
}
