//go:build !linux

package procscan

// Stat has no answer where there is no inotify: the numbers it would return
// describe a filesystem the tool cannot watch anything on. Returning a zero
// Target here would let the caller compare it against an empty watch table and
// conclude "fits", which is the one direction this project never lies in.
func Stat(path string) (Target, error) { return Target{}, ErrUnsupported }
