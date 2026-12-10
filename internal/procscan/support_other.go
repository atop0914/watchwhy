//go:build !linux

package procscan

// inotifyPlatform is false everywhere else. The code below still compiles there
// (it is only file reading), which is precisely why the refusal has to be
// explicit: nothing else would stop it from reporting an empty, believable
// answer.
const inotifyPlatform = false
