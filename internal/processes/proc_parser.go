package processes

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Times in /proc/<pid>/stat are in units of 1/sysconf(_SC_CLK_TCK) seconds.
// That's 100 on all architectures we build for, and asking requires CGO.
const PROC_TICK = 10 * time.Millisecond

// Contents of some files in /proc/<pid>/
type procFiles struct {
	Stat    string
	Status  string
	Cmdline string
}

// System wide numbers needed for making sense of the per-process ones
type procSystemInfo struct {
	Now           time.Time
	Uptime        time.Duration // At Now, including time spent suspended
	MemoryTotalKb uint64
}

// The parts of /proc/<pid>/stat that we care about
type procStat struct {
	pid        int
	name       string
	state      string
	ppid       int
	cpuTime    time.Duration // User + system
	startTicks uint64        // PROC_TICKs between system boot and process start
}

// For the file format, see "man proc_pid_stat"
func parseProcStat(stat string) (*procStat, error) {
	// The name is in parentheses, and can itself contain both spaces and
	// parentheses. Nothing after it can.
	nameStart := strings.IndexByte(stat, '(')
	nameEnd := strings.LastIndexByte(stat, ')')
	if nameStart < 0 || nameEnd < nameStart {
		return nil, fmt.Errorf("no process name in stat <%q>", stat)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(stat[:nameStart]))
	if err != nil {
		return nil, fmt.Errorf("failed to parse pid from stat <%q>: %v", stat, err)
	}

	// The man page numbers the fields from 1, and the first one after the name
	// is number 3
	const firstFieldNumber = 3
	const lastFieldNumber = 22
	fields := strings.Fields(stat[nameEnd+1:])
	if len(fields) <= lastFieldNumber-firstFieldNumber {
		return nil, fmt.Errorf("too few fields in stat <%q>", stat)
	}
	field := func(number int) string {
		return fields[number-firstFieldNumber]
	}

	ppid, err := strconv.Atoi(field(4))
	if err != nil {
		return nil, fmt.Errorf("failed to parse ppid from stat <%q>: %v", stat, err)
	}

	userTicks, err := strconv.ParseUint(field(14), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("failed to parse user time from stat <%q>: %v", stat, err)
	}

	systemTicks, err := strconv.ParseUint(field(15), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("failed to parse system time from stat <%q>: %v", stat, err)
	}

	startTicks, err := strconv.ParseUint(field(22), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("failed to parse start time from stat <%q>: %v", stat, err)
	}

	return &procStat{
		pid:        pid,
		name:       stat[nameStart+1 : nameEnd],
		state:      field(3),
		ppid:       ppid,
		cpuTime:    time.Duration(userTicks+systemTicks) * PROC_TICK,
		startTicks: startTicks,
	}, nil
}

// Get effective UID and resident memory size from /proc/<pid>/status. Kernel
// threads and zombies have no memory of their own, and get 0.
//
// For the file format, see "man proc_pid_status"
func parseProcStatus(status string) (uid int, rssKb int, err error) {
	uid = -1

	for line := range strings.Lines(status) {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "Uid":
			// Real, effective, saved and filesystem
			uids := strings.Fields(value)
			if len(uids) < 2 {
				return 0, 0, fmt.Errorf("too few UIDs in status line <%q>", line)
			}
			uid, err = strconv.Atoi(uids[1])
			if err != nil {
				return 0, 0, fmt.Errorf("failed to parse UID from status line <%q>: %v", line, err)
			}

		case "VmRSS":
			// Example: "    7956 kB"
			number := strings.TrimSuffix(strings.TrimSpace(value), " kB")
			rssKb, err = strconv.Atoi(number)
			if err != nil {
				return 0, 0, fmt.Errorf("failed to parse RSS from status line <%q>: %v", line, err)
			}
		}
	}

	if uid < 0 {
		return 0, 0, fmt.Errorf("no UID in status <%q>", status)
	}

	return uid, rssKb, nil
}

// Processes decide their own names and command lines, so anything can be in
// there, terminal escape sequences included. Make it printable.
func toPrintable(s string) string {
	return strings.Map(func(r rune) rune {
		// Common in scripts passed on the command line
		if r == '\n' {
			return ' '
		}

		// Invalid UTF-8 shows up as RuneError
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
}

// Turn the contents of /proc/<pid>/cmdline into what ps would have shown
func procCmdlineToString(cmdline string, stat *procStat) string {
	// Arguments are NUL terminated
	cmdline = strings.TrimRight(cmdline, "\x00")
	if cmdline != "" {
		return toPrintable(strings.ReplaceAll(cmdline, "\x00", " "))
	}

	// Kernel threads and zombies have no command line
	bracketed := "[" + toPrintable(stat.name) + "]"
	if stat.state == "Z" {
		return bracketed + " <defunct>"
	}
	return bracketed
}

// Get the exact arguments from the contents of /proc/<pid>/cmdline.
//
// Returns nil if there is at most one argument. That one can be a whole command
// line, since some processes replace theirs with a single string: "nginx: worker
// process". Those have to be split like command lines from ps.
func procCmdlineToArgs(cmdline string) []string {
	// Arguments are NUL terminated
	args := strings.Split(strings.TrimSuffix(cmdline, "\x00"), "\x00")

	// Processes replacing their command lines can leave any number of NULs after
	// the new one
	if strings.Join(args[1:], "") == "" {
		return nil
	}

	for i, arg := range args {
		args[i] = toPrintable(arg)
	}
	return args
}

// Parents and children are not filled in, GetAll() does that.
func parseProcFiles(files procFiles, system procSystemInfo) (*Process, error) {
	stat, err := parseProcStat(files.Stat)
	if err != nil {
		return nil, err
	}

	uid, rssKb, err := parseProcStatus(files.Status)
	if err != nil {
		return nil, fmt.Errorf("failed to parse status for pid %d: %w", stat.pid, err)
	}

	// Slightly negative for processes started after we checked the uptime
	age := system.Uptime - time.Duration(stat.startTicks)*PROC_TICK

	cpuPercent := 0.0
	if age > 0 {
		cpuPercent = 100.0 * float64(stat.cpuTime) / float64(age)
	}

	memoryPercent := 0.0
	if system.MemoryTotalKb > 0 {
		memoryPercent = 100.0 * float64(rssKb) / float64(system.MemoryTotalKb)
	}

	return &Process{
		Pid:   stat.pid,
		ppid:  stat.ppid,
		RssKb: rssKb,

		// Round(0) strips the monotonic clock reading, which stops while the
		// system is suspended
		startTime:  system.Now.Round(0).Add(-age),
		startTicks: &stat.startTicks,

		Username:      uidToUsername(uid),
		cpuPercent:    &cpuPercent,
		CpuTime:       &stat.cpuTime,
		CpuTimeTotal:  &stat.cpuTime,
		memoryPercent: &memoryPercent,
		Cmdline:       procCmdlineToString(files.Cmdline, stat),
		args:          procCmdlineToArgs(files.Cmdline),
	}, nil
}
