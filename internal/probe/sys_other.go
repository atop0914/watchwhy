//go:build !linux

package probe

// real is a refusal on every other platform. The command already refuses to
// scan without inotify, so this path is defence in depth: if a future caller
// reaches it, the answer must be "no evidence, and here is why" rather than an
// empty trial that could be mistaken for a grant.
type real struct{}

func (real) init1() (int, error)               { return -1, ErrUnsupported }
func (real) addWatch(int, string) (int, error) { return -1, ErrUnsupported }
func (real) rmWatch(int, uint32) error         { return ErrUnsupported }
func (real) closeFD(int) error                 { return ErrUnsupported }
