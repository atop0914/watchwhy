// Package env says what is known about the surroundings the ledger was
// measured in: whether this process shares a mount namespace with pid 1,
// which user namespace its uid belongs to, and whether the claim that a
// container draws from the host's budget is sayable at all.
//
// Each answer has three shapes and an unreadable file is unknown — never the
// reassuring value. Nothing here touches the kernel: readings arrive from
// procscan and limits, and the classification is pure so fixtures can produce
// every state without asking the real /proc for one it is not in.
package env

import (
	"fmt"
	"strconv"
	"strings"
)

// MountState is the answer to "same mount namespace as pid 1?".
type MountState string

// The three mount-namespace answers. There is deliberately no "initial" state:
// inside a container pid 1 is the container's init, and matching it proves
// nothing about the host's initial namespace. The report may only say "same
// as pid 1" or "different from pid 1".
const (
	Same         MountState = "same"
	Different    MountState = "different"
	MountUnknown MountState = "unknown"
)

// MountNS is the mount-namespace comparison, with the two inode numbers it
// compared so the answer can be checked by the reader.
type MountNS struct {
	State            MountState
	SelfIno, Pid1Ino uint64
	Problem          string
}

// JudgeMount compares the two inode numbers. When either stat failed the
// answer is unknown and both failures are kept: picking one would hide which
// path the reader has to look at.
func JudgeMount(selfIno uint64, selfErr error, pid1Ino uint64, pid1Err error) MountNS {
	if selfErr != nil || pid1Err != nil {
		var parts []string
		if selfErr != nil {
			parts = append(parts, selfErr.Error())
		}
		if pid1Err != nil {
			parts = append(parts, pid1Err.Error())
		}
		return MountNS{State: MountUnknown, Problem: strings.Join(parts, "; ")}
	}
	if selfIno == pid1Ino {
		return MountNS{State: Same, SelfIno: selfIno, Pid1Ino: pid1Ino}
	}
	return MountNS{State: Different, SelfIno: selfIno, Pid1Ino: pid1Ino}
}

// UserNSState is the kind of user namespace the process's uid belongs to.
type UserNSState string

// The three user-namespace answers. Trivial is the initial user namespace's
// 1:1 full-range mapping; non-trivial is a namespace with its own uid map.
const (
	Trivial       UserNSState = "trivial"
	NonTrivial    UserNSState = "non-trivial"
	UserNSUnknown UserNSState = "unknown"
)

// UserNS is the parsed uid_map. Mapping is normalised to one line per range
// (ranges joined by "; ") so a rendering can show which mapping was judged.
type UserNS struct {
	State   UserNSState
	Mapping string
	Problem string
}

// fullRange is 2^32-1, the length the kernel prints for the initial user
// namespace's uid_map. Only a single line covering every id 1:1 is trivial:
// a shorter or shifted mapping is a namespace with its own id space.
const fullRange uint64 = 1<<32 - 1

// JudgeUIDMap parses a uid_map body and classifies it. A read error, an empty
// file and a malformed line are all unknown — each says the question was not
// answered, never that the mapping is trivial.
func JudgeUIDMap(raw string, err error) UserNS {
	if err != nil {
		return UserNS{State: UserNSUnknown, Problem: err.Error()}
	}
	var lines []string
	for n, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return UserNS{State: UserNSUnknown,
				Problem: fmt.Sprintf("line %d has %d fields, need 3", n+1, len(fields))}
		}
		var nums [3]uint64
		for i, f := range fields {
			v, perr := strconv.ParseUint(f, 10, 64)
			if perr != nil {
				return UserNS{State: UserNSUnknown,
					Problem: fmt.Sprintf("line %d field %q is not a number", n+1, f)}
			}
			nums[i] = v
		}
		if nums[2] == 0 {
			return UserNS{State: UserNSUnknown,
				Problem: fmt.Sprintf("line %d maps zero ids", n+1)}
		}
		lines = append(lines, fmt.Sprintf("%d %d %d", nums[0], nums[1], nums[2]))
	}
	if len(lines) == 0 {
		return UserNS{State: UserNSUnknown, Problem: "uid_map is empty"}
	}
	mapping := strings.Join(lines, "; ")
	if len(lines) == 1 && mapping == fmt.Sprintf("0 0 %d", fullRange) {
		return UserNS{State: Trivial, Mapping: mapping}
	}
	return UserNS{State: NonTrivial, Mapping: mapping}
}
