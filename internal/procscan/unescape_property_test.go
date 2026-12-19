package procscan

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// escapeMountPoint writes the escapes the kernel writes into mountinfo's fifth
// field. It is the writer side of the format, not a second copy of the reader:
// space, tab, newline and backslash are the four bytes seq_escape turns into
// three-digit octal. Pinning the round trip against this definition is what
// turns unescapeOctal from "looks right on /media/My\040Disk" into a property
// that holds for every name the kernel can print.
func escapeMountPoint(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case ' ', '\t', '\n', '\\':
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func TestUnescapeOctalIsTheInverseOfTheKernelEscaping(t *testing.T) {
	// A byte alphabet that keeps the escaped bytes, the octal digits and bytes
	// above ASCII in the mix, so random names exercise every branch: a plain
	// byte, a byte the kernel escapes, an octal-looking digit run that must be
	// read as data, and invalid UTF-8 that must survive byte for byte.
	alphabet := []byte{'a', 'Z', '/', ' ', '\t', '\n', '\\', '0', '4', '7', '8', '9', 0x00, 0x7f, 0xff}
	samples := []string{
		"",
		"/",
		" ",
		"\t",
		"\n",
		"\\",
		"\\040",
		"\\134040", // an escaped backslash followed by literal digits
		"/media/My Disk",
		"/a\\b",
		"/a\tb\nc",
		"/a\000b",
	}
	rng := rand.New(rand.NewSource(20261221))
	for i := 0; i < 1500; i++ {
		buf := make([]byte, rng.Intn(24))
		for j := range buf {
			buf[j] = alphabet[rng.Intn(len(alphabet))]
		}
		samples = append(samples, string(buf))
	}
	for _, s := range samples {
		escaped := escapeMountPoint(s)
		if got := unescapeOctal(escaped); got != s {
			t.Fatalf("unescapeOctal(escape(%q) = %q) = %q: the round trip changed the name", s, escaped, got)
		}
		if !strings.Contains(s, "\\") && unescapeOctal(s) != s {
			t.Fatalf("unescapeOctal(%q) = %q, but without a backslash nothing may change", s, unescapeOctal(s))
		}
		got := unescapeOctal(s)
		if len(got) > len(s) {
			t.Fatalf("unescapeOctal(%q) grew from %d to %d bytes", s, len(s), len(got))
		}
	}
	// One pass only: the kernel escapes a literal backslash as \134, so
	// \134040 names a backslash followed by the digits 040, not a space.
	if got, want := unescapeOctal(`/a\134040`), `/a\040`; got != want {
		t.Fatalf("unescapeOctal(`/a\\134040`) = %q, want %q: decoded the digits after an escaped backslash", got, want)
	}
}

func TestUnescapeOctalLeavesInvalidSequencesAsWritten(t *testing.T) {
	cases := []struct{ in, want string }{
		// Fewer than three digits: literal.
		{`/a\04`, `/a\04`},
		{`/a\4`, `/a\4`},
		{`/a\`, `/a\`},
		// A non-octal digit stops the escape.
		{`/a\08x`, `/a\08x`},
		{`/a\800`, `/a\800`},
		// Above 255 is not a byte, and the kernel never writes it.
		{`/a\400`, `/a\400`},
		{`/a\777`, `/a\777`},
	}
	for _, c := range cases {
		if got := unescapeOctal(c.in); got != c.want {
			t.Fatalf("unescapeOctal(%q) = %q, want %q (an invalid escape is literal text)", c.in, got, c.want)
		}
	}
}
