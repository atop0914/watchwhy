//go:build !linux

package procscan

// MountsOf, Find and FindEverywhere answer a question only a Linux filesystem
// can answer. On every other platform they refuse.
//
// An empty Walk here would be worse than an error: it says "this inode has no
// name", which is a claim about a filesystem that was never searched. The CLI
// never reaches these functions on such a platform (the scan fails first, and
// loudly), but a library caller can, so the refusal lives here too.

// MountsOf refuses: there is no mount table to read.
func MountsOf(uint64) ([]string, []BlindSpot, error) {
	return nil, nil, ErrUnsupported
}

// Find refuses: there is no inode identity to match against.
func Find([]string, []Key, WalkOptions) (Walk, error) {
	return Walk{}, ErrUnsupported
}

// FindEverywhere refuses for the same reason Find does.
func FindEverywhere([]Key, WalkOptions) (Walk, error) {
	return Walk{}, ErrUnsupported
}
