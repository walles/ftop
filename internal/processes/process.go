package processes

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/walles/ftop/internal/log"
	"github.com/walles/ftop/internal/util"
)

// We launch these all the time, pretend we are not so to not mess up the
// launched commands view.
var hiddenSelfChildCommands = map[string]struct{}{
	"iostat":  {},
	"netstat": {},
	"ps":      {},
}

// How old children count towards a process' nativity?
const NATIVITY_MAX_AGE = 60 * time.Second

// At least on macOS, ps' elapsed-time metric (etime) comes without decimals
const ETIME_PRECISION = time.Second

// Slowest I have seen on my system was around 1.2s with race detector enabled
// and the system "sleeping". But then, deltas of up to a bit over 3s have been
// reported as "SameAs() mismatch"es, indicating that running ps (including our
// parsing) could take over 2s. Go with a higher number than that to be safe.
const MAX_PS_DURATION = 5 * time.Second

// Tolerance for matching same-PID processes across snapshots. If PIDs match and
// start times match within this tolerance, we consider it the same process.
//
// Processes with exact start times have to match exactly, see SameAs().
const SAME_PROCESS_STARTTIME_TOLERANCE = ETIME_PRECISION + MAX_PS_DURATION

type Process struct {
	Pid      int
	ppid     int // The init process can have 0 here, meaning it has no parent
	children []*Process
	parent   *Process

	Cmdline string // "git clone git@github.com:walles/ftop.git"

	// ["git", "clone", "git@github.com:walles/ftop.git"], exactly as passed to the
	// process except for unprintable characters having been replaced. Nil if we
	// don't know, then Cmdline is all there is. Don't modify, copies of a Process
	// share this.
	args []string

	// "[2]", for disambiguating multiple processes with the same Command, or "" if the command is already unique
	DeduplicationSuffix string

	startTime time.Time

	// Identifies the process together with the PID, see SameAs(). Counted in
	// PROC_TICKs since boot, so unlike startTime it's unaffected by system clock
	// changes. Nil for processes coming from ps.
	startTicks *uint64

	Username string

	RssKb         int
	memoryPercent *float64

	cpuPercent   *float64
	CpuTime      *time.Duration // Since ftop started
	CpuTimeTotal *time.Duration // Since the process started

	// Count of children younger than NATIVITY_MAX_AGE
	Nativity int

	// Birth timestamps for all now-dead children, used for nativity calculation
	deadChildrenBirthTimes []time.Time
}

var uidToUsernameCache = map[int]string{}

// Command name and PID.
// Example return value:
//
//	bash(1234)
func (p *Process) String() string {
	return fmt.Sprintf("%s(%d)", p.Command(), p.Pid)
}

func (p *Process) Parent() *Process {
	return p.parent
}

func (p *Process) Children() []*Process {
	return p.children
}

// For tests only: Makes child one of p's children, and p the parent of child.
//
// Not in a _test.go file, since tests in other packages would not see it there.
//
// Links only, no PID bookkeeping, so the result is a hierarchy and not a
// complete stand-in for what GetAll() reports.
func (p *Process) AddChild(child *Process) {
	child.parent = p
	p.children = append(p.children, child)
}

func (p *Process) StartTime() time.Time {
	return p.startTime
}

func (p *Process) Command() string {
	if p.args != nil {
		return argsToCommand(p.args)
	}

	return cmdlineToCommand(p.Cmdline, p.Pid, p.Username)
}

// Command line split into arguments. Example return value:
//
//	["/usr/bin/git", "clone", "git@github.com:walles/ftop.git"]
//
// If we don't know the exact arguments, we guess using path coalescing, matching
// command parsing.
//
// If path coalescing fails, falls back to a plain space split of the raw
// command line string. This preserves all arguments for display purposes,
// unlike Command() which falls back to the executable name only.
func (p *Process) DisplayCommandLine() []string {
	if p.args != nil {
		return slices.Clone(p.args)
	}

	commandLine, err := cmdlineToSlice(p.Cmdline, exists)
	if err != nil {
		// Fall back to plain space split rather than discarding arguments.
		// Command() uses a different fallback (comm= from ps) because it needs
		// a usable command name; here we prefer showing all args over accuracy.
		log.Debugf("Failed to slice command line for process %d, falling back to space split: %v", p.Pid, err)
		return strings.Fields(p.Cmdline)
	}

	return commandLine
}

// The executable name may or may not include a path, which may or may not
// include spaces.
func getExecutableForPid(pid int) (string, error) {
	command := []string{
		"/bin/ps",
		"-p",
		strconv.Itoa(pid),
		"-o",
		"comm=",
	}

	comm := ""
	err := util.Exec(command, func(line string) error {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return nil
		}

		if comm == "" {
			comm = trimmed
			return nil
		}

		return fmt.Errorf("expected one comm line, got additional line <%s>", line)
	})
	if err != nil {
		return "", fmt.Errorf("failed to get comm for pid %d: %w", pid, err)
	}

	if comm == "" {
		return "", fmt.Errorf("no comm value found for pid %d", pid)
	}

	return comm, nil
}

func uidToUsername(uid int) string {
	if username, found := uidToUsernameCache[uid]; found {
		return username
	}

	uidString := strconv.FormatInt(int64(uid), 10)
	username := uidString // Fallback when lookup fails

	user, err := user.LookupId(uidString)
	if err == nil {
		username = user.Username
	}

	uidToUsernameCache[uid] = username
	return username
}

// Inconsistent times reported. Can indicate hibernation on laptops. Process
// start times would be off, so let's just not report anything right now. Later
// should work.
type timeAnomalyError error

func GetAll() ([]*Process, error) {
	processes, err := getAllForPlatform()
	if err != nil {
		return nil, err
	}

	// Resolve parent-child relationships
	resolveLinks(processes)

	// Without this, the ps, iostat and netstat processes we keep launching would
	// mess up the launched commands view.
	removeSelfChildren(processes, os.Getpid())

	processList := make([]*Process, 0, len(processes))
	for _, proc := range processes {
		processList = append(processList, proc)
	}
	return processList, nil
}

// On entry, this function assumes that all processes have a "ppid" field
// containing the PID of their parent process.
//
// When done, all processes will have a "parent" field with a reference to the
// process' parent process object.
//
// Also, all processes will have a (possibly empty) "children" field containing
// a set of references to child processes.
func resolveLinks(processes map[int]*Process) {
	for _, proc := range processes {
		if proc.ppid == 0 {
			if proc.Pid != 1 {
				log.Infof("Non-init process without parent PID: %s", proc.String())
			}
			proc.parent = nil
			continue
		}

		parent, found := processes[proc.ppid]
		if !found {
			log.Infof("Failed to find parent process %d for process %s", proc.ppid, proc.String())
			proc.parent = nil
			continue
		}
		proc.parent = parent

		// Found our parent, say hello!
		proc.parent.children = append(proc.parent.children, proc)
	}
}

func removeSelfChildren(processes map[int]*Process, selfPid int) {
	selfProcess, found := processes[selfPid]
	if !found {
		return
	}

	keptChildren := make([]*Process, 0)
	toDelete := make([]int, 1)
	for _, child := range selfProcess.children {
		if !shouldHideSelfChild(child) {
			keptChildren = append(keptChildren, child)
			continue
		}

		child.parent = nil
		toDelete = append(toDelete, child.Pid)
	}
	for _, pid := range toDelete {
		delete(processes, pid)
	}

	selfProcess.children = keptChildren
}

func shouldHideSelfChild(child *Process) bool {
	_, shouldHide := hiddenSelfChildCommands[child.Command()]
	return shouldHide
}

func fillInNativities(processes map[int]*Process) {
	now := time.Now()

	for _, proc := range processes {
		nativity := 0

		// Living children
		for _, child := range proc.children {
			age := now.Sub(child.startTime)
			if age > NATIVITY_MAX_AGE {
				continue
			}

			nativity += 1
		}

		// Dead children
		for _, birthTime := range proc.deadChildrenBirthTimes {
			age := now.Sub(birthTime)
			if age > NATIVITY_MAX_AGE {
				continue
			}

			nativity += 1
		}

		proc.Nativity = nativity
	}
}

func (p *Process) CpuPercentString() string {
	if p.cpuPercent == nil {
		return "--"
	}

	return fmt.Sprintf("%.0f%%", *p.cpuPercent)
}

func (p *Process) RamPercentString() string {
	if p.memoryPercent == nil {
		return "--"
	}

	return fmt.Sprintf("%.0f%%", *p.memoryPercent)
}

// Converts cpuTime to a string. Example outputs:
//
//	45s
//	39m02s
//	2h09m
//	1d04h
func (p *Process) CpuTimeString() string {
	if p.CpuTime == nil {
		return "--"
	}

	return util.FormatDuration(*p.CpuTime)
}

func haveExactStartTimes(a, b *Process) bool {
	return a.startTicks != nil && b.startTicks != nil
}

func (p *Process) SameAs(other *Process) bool {
	if p.Pid != other.Pid {
		return false
	}

	if haveExactStartTimes(p, other) {
		return *p.startTicks == *other.startTicks
	}

	delta := p.startTime.Sub(other.startTime).Abs()

	return delta <= SAME_PROCESS_STARTTIME_TOLERANCE
}

func (p *Process) IsAlive() bool {
	err := syscall.Kill(p.Pid, 0)
	if err == nil {
		return true
	}

	return errors.Is(err, syscall.EPERM)
}
