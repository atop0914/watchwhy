// Package jsonreport turns one measured report into the JSON document the
// command prints with -json.
//
// The shape is built for machines, and the one rule it must never break is the
// same rule the text report keeps: "not measured" and "measured as empty" are
// two different answers. A JSON null means the question was not asked or the
// value could not be read; 0 and [] mean it was measured and that is what was
// found. Every list in this document is therefore initialised to a non-nil
// empty slice, and every scalar that can be missing is a pointer so a zero
// limit can never be mistaken for an unreadable one.
//
// Nothing in this package touches the OS. It takes the same limits, scan,
// verdict, path answers and groups the text report is rendered from, so the
// two outputs are two encodings of one measurement rather than two scans.
package jsonreport

import (
	"github.com/atop0914/watchwhy/internal/env"
	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/pathfind"
	"github.com/atop0914/watchwhy/internal/probe"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/repeat"
	"github.com/atop0914/watchwhy/internal/want"
)

// SchemaVersion is the version of the JSON shape. It is an integer field in
// every document so a consumer can refuse a shape it does not know.
const SchemaVersion = 1

// Report is the whole JSON document.
type Report struct {
	SchemaVersion int         `json:"schema_version"`
	UID           int         `json:"uid"`
	Limits        Limits      `json:"limits"`
	Environment   Environment `json:"environment"`
	Headroom      Headroom    `json:"headroom"`
	Ledger        Ledger      `json:"ledger"`
	Want          *Want       `json:"want"`
	Paths         *Paths      `json:"paths"`
	ByPath        *ByPath     `json:"by_path"`
}

// Limits is the three inotify limits. A limit that could not be read has
// value == nil and a non-null error; a limit that was read as zero has
// value == 0 (a pointer to zero) and error == nil.
type Limits struct {
	Dir              string     `json:"dir"`
	MaxUserWatches   LimitValue `json:"max_user_watches"`
	MaxUserInstances LimitValue `json:"max_user_instances"`
	MaxQueuedEvents  LimitValue `json:"max_queued_events"`
}

// LimitValue is one limit reading. Value and Error are exactly one of them
// non-null: the number when it was read, or why it was not.
type LimitValue struct {
	Value *int    `json:"value"`
	Error *string `json:"error"`
}

// Environment is the three surroundings readings. Each is three-valued and
// unreadable is unknown, never the reassuring value.
type Environment struct {
	MountNamespace   MountNamespace   `json:"mount_namespace"`
	LimitWritability LimitWritability `json:"limit_writability"`
	UserNamespace    UserNamespace    `json:"user_namespace"`
}

// MountNamespace compares this process with pid 1. State is same, different
// or unknown; the inodes are null for unknown, and error then says why.
type MountNamespace struct {
	State     string  `json:"state"`
	SelfInode *uint64 `json:"self_inode"`
	Pid1Inode *uint64 `json:"pid1_inode"`
	Error     *string `json:"error"`
}

// LimitWritability is whether opening the watch-limit file for writing was
// accepted. State is writable, read-only or unknown.
type LimitWritability struct {
	State string  `json:"state"`
	Error *string `json:"error"`
}

// UserNamespace is the kind of uid_map the subject sees. State is trivial,
// non-trivial or unknown; mapping is null for unknown.
type UserNamespace struct {
	State   string  `json:"state"`
	Mapping *string `json:"mapping"`
	Error   *string `json:"error"`
}

// Headroom is how much of each limit is left for this UID. Left is null when
// the corresponding limit could not be read; Scope says whose budget this is
// (the host's, this user namespace's, or unknown).
type Headroom struct {
	InstancesLeft *int   `json:"instances_left"`
	WatchesLeft   *int   `json:"watches_left"`
	Scope         string `json:"scope"`
}

// Ledger is the account for the subject UID. Totals are always over the whole
// scan, never over the -min-watches view: holders is the filtered detail and
// holders_hidden says how many rows that view left out.
type Ledger struct {
	Complete       bool         `json:"complete"`
	ProcessesRead  int          `json:"processes_read"`
	InstancesInUse int          `json:"instances_in_use"`
	WatchesInUse   int          `json:"watches_in_use"`
	Holders        []Holder     `json:"holders"`
	HoldersHidden  int          `json:"holders_hidden"`
	OtherProcesses int          `json:"other_processes"`
	Gaps           []Gap        `json:"gaps"`
	Truncations    []Truncation `json:"truncations"`
	Identity       []Identity   `json:"identity"`
}

// Holder is one listed process holding at least one inotify descriptor.
type Holder struct {
	PID       int    `json:"pid"`
	Watches   int    `json:"watches"`
	Instances int    `json:"instances"`
	Command   string `json:"command"`
}

// Gap is one process the scan could not read.
type Gap struct {
	PID    int    `json:"pid"`
	Reason string `json:"reason"`
}

// Truncation is one budget that ended the scan early. PID is 0 for the
// process budget; Kind is processes or descriptors.
type Truncation struct {
	PID   int    `json:"pid"`
	Kind  string `json:"kind"`
	Limit int    `json:"limit"`
}

// Identity is a holder whose effective UID differs from the real UID the
// kernel charges.
type Identity struct {
	PID          int `json:"pid"`
	EffectiveUID int `json:"effective_uid"`
	RealUID      int `json:"real_uid"`
}

// Want is the -want answer. It is null when -want was not asked; when present
// every unreadable number inside it is null rather than zero.
type Want struct {
	Path             string   `json:"path"`
	Dev              uint64   `json:"dev"`
	Ino              uint64   `json:"ino"`
	State            string   `json:"state"`
	Reason           *string  `json:"reason"`
	Hits             []Hit    `json:"hits"`
	WatchLimit       *int     `json:"watch_limit"`
	WatchLeft        *int     `json:"watch_left"`
	InstanceLimit    *int     `json:"instance_limit"`
	InstanceLeft     *int     `json:"instance_left"`
	Gaps             int      `json:"gaps"`
	Truncations      int      `json:"truncations"`
	UnreadableLimits []string `json:"unreadable_limits"`
	Caveat           *string  `json:"caveat"`
	Probe            *Probe   `json:"probe"`
}

// Hit is one existing watch on the -want target.
type Hit struct {
	PID     int    `json:"pid"`
	FD      int    `json:"fd"`
	WD      int    `json:"wd"`
	Mask    uint32 `json:"mask"`
	Command string `json:"command"`
}

// Probe is what the opt-in trial add_watch observed. It is null when -probe
// did not run. Call, errno and reason are null where the outcome has none
// (a grant has no failing call, no errno and no reason).
type Probe struct {
	Outcome string  `json:"outcome"`
	Call    *string `json:"call"`
	Errno   *string `json:"errno"`
	Reason  *string `json:"reason"`
	Note    *string `json:"note"`
}

// Paths is the -paths answer. It is null when -paths was not asked. Answers
// is [] when there were no watches to resolve; Walk is null in that case
// because no search ran.
type Paths struct {
	Answers []PathAnswer `json:"answers"`
	Walk    *Walk        `json:"walk"`
}

// PathAnswer is what the search found for one watched inode. Names is []
// when none was found, and Missing then names the reason; Missing is null
// when a name exists.
type PathAnswer struct {
	Dev     uint64  `json:"dev"`
	Ino     uint64  `json:"ino"`
	Names   []Name  `json:"names"`
	Missing *string `json:"missing"`
	Denied  int     `json:"denied"`
	More    bool    `json:"more"`
}

// Name is one directory entry naming an inode. Evidence is direct or resolved
// (a symbolic link that leads to the inode).
type Name struct {
	Path     string `json:"path"`
	Evidence string `json:"evidence"`
}

// Walk is the surface a path search covered.
type Walk struct {
	Roots        []string `json:"roots"`
	EntriesRead  int      `json:"entries_read"`
	EntriesLimit int      `json:"entries_limit"`
	Truncated    bool     `json:"truncated"`
	StoppedAll   bool     `json:"stopped_all"`
	Denied       int      `json:"denied"`
	Vanished     int      `json:"vanished"`
}

// ByPath is the -by-path grouping. It is null when -by-path was not asked.
type ByPath struct {
	Watches int     `json:"watches"`
	Groups  []Group `json:"groups"`
}

// Group is every watch row pointing at one (device, inode), built from the
// whole scan: the -min-watches view never shrinks it.
type Group struct {
	Dev       uint64        `json:"dev"`
	Ino       uint64        `json:"ino"`
	Watches   int           `json:"watches"`
	Instances int           `json:"instances"`
	Processes int           `json:"processes"`
	Holders   []GroupHolder `json:"holders"`
	Name      *GroupName    `json:"name"`
}

// GroupHolder is one watch row in a group.
type GroupHolder struct {
	PID     int    `json:"pid"`
	FD      int    `json:"fd"`
	WD      int    `json:"wd"`
	Mask    uint32 `json:"mask"`
	Command string `json:"command"`
}

// GroupName is the path answer for a group. It is null only when the group
// was built without a path search at all.
type GroupName struct {
	Names   []Name  `json:"names"`
	Missing *string `json:"missing"`
	Denied  int     `json:"denied"`
	More    bool    `json:"more"`
}

// PathInput is the -paths result as the command has it. Empty means the UID
// holds no watch, so there was nothing to search and Walk was never run.
type PathInput struct {
	Answers []pathfind.Answer
	Walk    procscan.Walk
	Empty   bool
}

// Input is everything the document is built from. Holders is the unfiltered
// holder list, Shown the -min-watches view, Hidden how many rows that view
// left out; the command computes the three once and hands the same ones to
// the text renderer.
type Input struct {
	Limits  limits.Limits
	Mount   env.MountNS
	Write   limits.WriteAccess
	User    env.UserNS
	Scope   string
	Scan    procscan.Result
	Holders []procscan.Process
	Shown   []procscan.Process
	Hidden  int
	Want    *want.Verdict
	Paths   *PathInput
	ByPath  *repeat.Report
}

// Build assembles the document. Nil slices in the input become empty arrays
// in the output, and unrequested sections stay nil pointers (JSON null).
func Build(in Input) Report {
	return Report{
		SchemaVersion: SchemaVersion,
		UID:           in.Scan.UID,
		Limits:        buildLimits(in.Limits),
		Environment:   buildEnvironment(in.Mount, in.Write, in.User),
		Headroom:      buildHeadroom(in.Limits, in.Scan, in.Scope),
		Ledger:        buildLedger(in.Scan, in.Holders, in.Shown, in.Hidden),
		Want:          buildWant(in.Want),
		Paths:         buildPaths(in.Paths),
		ByPath:        buildByPath(in.ByPath),
	}
}

func buildLimits(l limits.Limits) Limits {
	return Limits{
		Dir:              l.Dir,
		MaxUserWatches:   limitValue(l.Watch),
		MaxUserInstances: limitValue(l.Inst),
		MaxQueuedEvents:  limitValue(l.Queue),
	}
}

func limitValue(v limits.Value) LimitValue {
	if !v.Known {
		return LimitValue{Error: ptrText(v.Problem, "not readable")}
	}
	n := v.Number
	return LimitValue{Value: &n}
}

func buildEnvironment(m env.MountNS, w limits.WriteAccess, u env.UserNS) Environment {
	out := Environment{
		MountNamespace:   MountNamespace{State: string(m.State)},
		LimitWritability: LimitWritability{State: string(w.State)},
		UserNamespace:    UserNamespace{State: string(u.State)},
	}
	switch m.State {
	case env.Same, env.Different:
		self, pid1 := m.SelfIno, m.Pid1Ino
		out.MountNamespace.SelfInode = &self
		out.MountNamespace.Pid1Inode = &pid1
	default:
		out.MountNamespace.Error = ptrText(m.Problem, "could not compare")
	}
	if w.State == limits.WriteUnknown {
		out.LimitWritability.Error = ptrText(w.Problem, "could not probe")
	}
	switch u.State {
	case env.Trivial, env.NonTrivial:
		mapping := u.Mapping
		out.UserNamespace.Mapping = &mapping
	default:
		out.UserNamespace.Error = ptrText(u.Problem, "uid_map unreadable")
	}
	return out
}

func buildHeadroom(l limits.Limits, scan procscan.Result, scope string) Headroom {
	h := Headroom{Scope: scope}
	if l.Inst.Known {
		left := l.Inst.Number - scan.InstanceCount()
		h.InstancesLeft = &left
	}
	if l.Watch.Known {
		left := l.Watch.Number - scan.WatchCount()
		h.WatchesLeft = &left
	}
	return h
}

func buildLedger(scan procscan.Result, all, shown []procscan.Process, hidden int) Ledger {
	l := Ledger{
		Complete:       scan.Complete(),
		ProcessesRead:  len(scan.Processes),
		InstancesInUse: scan.InstanceCount(),
		WatchesInUse:   scan.WatchCount(),
		Holders:        make([]Holder, 0, len(shown)),
		HoldersHidden:  hidden,
		OtherProcesses: len(scan.Processes) - len(all),
		Gaps:           make([]Gap, 0, len(scan.Gaps)),
		Truncations:    make([]Truncation, 0, len(scan.Truncations)),
		Identity:       make([]Identity, 0),
	}
	if l.OtherProcesses < 0 {
		l.OtherProcesses = 0
	}
	for _, p := range shown {
		l.Holders = append(l.Holders, Holder{
			PID:       p.PID,
			Watches:   p.WatchCount(),
			Instances: len(p.Instances),
			Command:   p.Comm,
		})
	}
	for _, g := range scan.Gaps {
		l.Gaps = append(l.Gaps, Gap{PID: g.PID, Reason: g.Reason})
	}
	for _, t := range scan.Truncations {
		l.Truncations = append(l.Truncations, Truncation{PID: t.PID, Kind: t.Kind, Limit: t.Limit})
	}
	for _, p := range all {
		if p.EffUID != p.RealUID {
			l.Identity = append(l.Identity, Identity{PID: p.PID, EffectiveUID: p.EffUID, RealUID: p.RealUID})
		}
	}
	return l
}

func buildWant(v *want.Verdict) *Want {
	if v == nil {
		return nil
	}
	w := &Want{
		Path:             v.Target.Path,
		Dev:              v.Target.Dev,
		Ino:              v.Target.Ino,
		State:            string(v.State),
		Hits:             make([]Hit, 0, len(v.Hits)),
		Gaps:             v.Gaps,
		Truncations:      v.Truncations,
		UnreadableLimits: append([]string{}, v.Unreadable...),
	}
	if v.Reason != "" {
		w.Reason = ptrText(string(v.Reason), "")
	}
	for _, h := range v.Hits {
		w.Hits = append(w.Hits, Hit{PID: h.PID, FD: h.FD, WD: h.WD, Mask: h.Mask, Command: h.Comm})
	}
	if v.WatchKnown {
		limit, left := v.WatchLimit, v.WatchLeft
		w.WatchLimit, w.WatchLeft = &limit, &left
	}
	if v.InstKnown {
		limit, left := v.InstLimit, v.InstLeft
		w.InstanceLimit, w.InstanceLeft = &limit, &left
	}
	if v.Caveat != "" {
		w.Caveat = ptrText(v.Caveat, "")
	}
	w.Probe = buildProbe(v.Probe)
	return w
}

func buildProbe(p *want.Probe) *Probe {
	if p == nil {
		return nil
	}
	out := &Probe{Outcome: string(p.Outcome)}
	if p.Call != "" {
		out.Call = ptrText(string(p.Call), "")
	}
	if p.Errno != 0 {
		out.Errno = ptrText(probe.ErrnoName(p.Errno), "")
	}
	if p.Reason != "" {
		out.Reason = ptrText(string(p.Reason), "")
	}
	if p.Note != "" {
		out.Note = ptrText(p.Note, "")
	}
	return out
}

func buildPaths(p *PathInput) *Paths {
	if p == nil {
		return nil
	}
	out := &Paths{Answers: make([]PathAnswer, 0, len(p.Answers))}
	for _, a := range p.Answers {
		pa := PathAnswer{
			Dev:    a.Key.Dev,
			Ino:    a.Key.Ino,
			Names:  make([]Name, 0, len(a.Names)),
			Denied: a.Denied,
			More:   a.More,
		}
		for _, n := range a.Names {
			pa.Names = append(pa.Names, Name{Path: n.Path, Evidence: string(n.Evidence)})
		}
		if len(a.Names) == 0 && a.Missing != "" {
			pa.Missing = ptrText(string(a.Missing), "")
		}
		out.Answers = append(out.Answers, pa)
	}
	if !p.Empty {
		w := &Walk{
			Roots:        append(make([]string, 0, len(p.Walk.Roots)), p.Walk.Roots...),
			EntriesRead:  p.Walk.Entries,
			EntriesLimit: p.Walk.Limit,
			Truncated:    p.Walk.Truncated,
			StoppedAll:   p.Walk.StoppedAll,
			Denied:       p.Walk.Denied(),
			Vanished:     p.Walk.Vanished(),
		}
		out.Walk = w
	}
	return out
}

func buildByPath(r *repeat.Report) *ByPath {
	if r == nil {
		return nil
	}
	out := &ByPath{
		Watches: r.Watches,
		Groups:  make([]Group, 0, len(r.Groups)),
	}
	for _, g := range r.Groups {
		grp := Group{
			Dev:       g.Key.Dev,
			Ino:       g.Key.Ino,
			Watches:   g.Watches,
			Instances: g.Instances,
			Processes: g.Processes,
			Holders:   make([]GroupHolder, 0, len(g.Holders)),
		}
		for _, h := range g.Holders {
			grp.Holders = append(grp.Holders, GroupHolder{
				PID:     h.PID,
				FD:      h.FD,
				WD:      h.WD,
				Mask:    h.Mask,
				Command: h.Comm,
			})
		}
		if g.Answer != nil {
			name := &GroupName{
				Names:  make([]Name, 0, len(g.Answer.Names)),
				Denied: g.Answer.Denied,
				More:   g.Answer.More,
			}
			for _, n := range g.Answer.Names {
				name.Names = append(name.Names, Name{Path: n.Path, Evidence: string(n.Evidence)})
			}
			if len(g.Answer.Names) == 0 && g.Answer.Missing != "" {
				name.Missing = ptrText(string(g.Answer.Missing), "")
			}
			grp.Name = name
		}
		out.Groups = append(out.Groups, grp)
	}
	return out
}

func ptrText(s, fallback string) *string {
	if s == "" {
		s = fallback
	}
	v := s
	return &v
}
