//go:build !linux

package limits

// probeWrite refuses: without /proc/sys there is no limit file whose
// writability could be observed, and calling that "read-only" would claim a
// fact about a mount that does not exist here.
func probeWrite(path string) WriteAccess {
	return WriteAccess{State: WriteUnknown, Problem: path + ": no /proc/sys on this platform"}
}
