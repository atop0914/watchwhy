package main

import (
	"fmt"
	"path/filepath"

	"github.com/atop0914/watchwhy/internal/env"
	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/procscan"
)

// environment is what is known about the surroundings the ledger was measured
// in. Every reading is derived from the same -proc and -sys roots the rest of
// the command reads, so fixtures can produce each state without asking the
// real /proc for one it may not be in.
type environment struct {
	Mount env.MountNS
	Write limits.WriteAccess
	User  env.UserNS
}

// readEnvironment asks the three environment questions. The paths are built
// here from the roots, never hardcoded to /proc, so the fixture table is the
// only table these answers can come from.
func readEnvironment(procRoot, sysDir string) environment {
	selfIno, selfErr := procscan.NSInode(filepath.Join(procRoot, "self", "ns", "mnt"))
	pid1Ino, pid1Err := procscan.NSInode(filepath.Join(procRoot, "1", "ns", "mnt"))
	uidMap, uidErr := procscan.ReadUIDMap(filepath.Join(procRoot, "self", "uid_map"))
	return environment{
		Mount: env.JudgeMount(selfIno, selfErr, pid1Ino, pid1Err),
		Write: limits.ProbeWrite(filepath.Join(sysDir, string(limits.MaxUserWatches))),
		User:  env.JudgeUIDMap(uidMap, uidErr),
	}
}

// renderEnvironment prints the three surroundings lines right after the
// limits. It is context for the ledger, not part of it: an unknown here is a
// fact about what this machine tells us, printed as unknown, and it does not
// change the exit code by itself.
func renderEnvironment(p *printer, e environment) {
	p.printf("\nenvironment\n")
	p.printf("  mount namespace\t%s\n", mountSentence(e.Mount))
	p.printf("  limit writability\t%s\n", writeSentence(e.Write))
	p.printf("  user namespace\t%s\n", userNSSentence(e.User))
}

// mountSentence never says "initial": pid 1 inside a container is the
// container's init, so matching it can only establish equality with that
// process, not with the host's first mount namespace.
func mountSentence(m env.MountNS) string {
	switch m.State {
	case env.Same:
		return fmt.Sprintf("same as pid 1 (inode %d)", m.SelfIno)
	case env.Different:
		return fmt.Sprintf("different from pid 1 (this process inode %d, pid 1 inode %d)", m.SelfIno, m.Pid1Ino)
	}
	return "unknown (" + m.Problem + ")"
}

// writeSentence states whether the limit file would accept a write. The
// read-only answer says the tool will not change it either and that it cannot
// be changed here; it offers no way to raise the value.
func writeSentence(w limits.WriteAccess) string {
	switch w.State {
	case limits.Writable:
		return "writable — this tool will not write it"
	case limits.ReadOnly:
		return "read-only — this tool will not change it either, and it cannot be changed here"
	}
	return "unknown (" + w.Problem + ")"
}

// userNSSentence decides whether the host-budget claim is sayable. Only the
// trivial full-range mapping shares the host's budget; a non-trivial mapping
// retracts that claim, and an unreadable map may not make it at all.
func userNSSentence(u env.UserNS) string {
	switch u.State {
	case env.Trivial:
		return fmt.Sprintf("trivial (%s) — this uid shares the host's budget across containers", u.Mapping)
	case env.NonTrivial:
		return fmt.Sprintf("non-trivial (%s) — this uid lives inside a user namespace, so the account above is scoped to that namespace, not the host's", u.Mapping)
	}
	return "unknown (" + u.Problem + ")"
}

// budgetScope words the scope of an unreadable limit's headroom line. The
// "across containers" claim is the host-budget claim, so it is printed only
// when uid_map showed the trivial mapping; inside a user namespace the scope
// is that namespace, and when the map was unreadable the scope stays unknown.
func budgetScope(u env.UserNS) string {
	switch u.State {
	case env.Trivial:
		return "shared by uid, across containers"
	case env.NonTrivial:
		return "charged inside this user namespace"
	}
	return "shared by uid; whether containers share it is unknown"
}
