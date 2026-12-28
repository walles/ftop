package processes

import (
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/walles/ftop/internal/assert"
	"github.com/walles/ftop/internal/util"
)

type testTimeInternal struct {
	wall uint64
	ext  int64
	loc  *time.Location
}

func withWallFromAndMonotonicFrom(wallSource, monotonicSource time.Time) time.Time {
	combined := *(*testTimeInternal)(unsafe.Pointer(&wallSource))
	combined.ext = (*(*testTimeInternal)(unsafe.Pointer(&monotonicSource))).ext

	return *(*time.Time)(unsafe.Pointer(&combined))
}

func TestGetAll(t *testing.T) {
	procs, err := GetAll()
	assert.Equal(t, err, nil)
	assert.Equal(t, true, len(procs) > 0)

	var self *Process
	for _, proc := range procs {
		if proc.Pid == os.Getpid() {
			self = proc
			break
		}
	}
	assert.Equal(t, false, self == nil)

	// Validate Pid field
	assert.Equal(t, os.Getpid(), self.Pid)

	// Validate ppid field
	assert.Equal(t, os.Getppid(), self.ppid)

	assert.Equal(t, true, self.Command() == "processes.test" || strings.Contains(self.Command(), "debug"))

	// Validate Username field
	assert.Equal(t, self.Username, util.GetCurrentUsername())

	// Validate RssKb field
	assert.Equal(t, true, self.RssKb > 0)

	// This ceiling is here to catch values that are wrong by an order of
	// magnitude, like bytes or pages reported as kilobytes, not to track how
	// much memory the test binary actually needs. That number grows as this
	// package gets more tests; with -race it was already at 46MB in August
	// 2026, so keep the headroom generous.
	const ONE_MB = 1024 * 1024
	const maxReasonableRssMb = 250
	if self.RssKb*1024 >= maxReasonableRssMb*ONE_MB {
		t.Errorf("Expected RSS below %dMB, was %dkB", maxReasonableRssMb, self.RssKb)
	}

	// If this is too little, feel free to increase it. But it should be low
	// enough to catch unreasonable values.
	assert.Equal(t, true, time.Since(self.startTime) < 30*time.Second)

	assert.Equal(t, false, self.CpuTime == nil)
	assert.Equal(t, true, *self.CpuTime >= 0)
	assert.Equal(t, true, *self.CpuTime < 30*time.Second)

	// Assume that only one test is running
	assert.Equal(t, self.DeduplicationSuffix, "")

	assert.SlicesEqual(t, self.children, []*Process{})

	assert.Equal(t, true, len(self.Cmdline) > 0)

	assert.Equal(t, true, *self.cpuPercent >= 0)

	assert.Equal(t, true, *self.memoryPercent >= 0)

	// Trace parents all the way up...
	proc := self
	for proc.parent != nil {
		proc = proc.parent
	}
	init := proc

	// ... and validate the init process.
	assert.Equal(t, 1, init.Pid)
	assert.Equal(t, 0, init.ppid)
	assert.Equal(t, true, len(init.children) > 0)
	assert.Equal(t, true, init.startTime.Before(self.startTime))
}

func TestRemoveSelfChildren_HidesHelpersButKeepsInteractiveChildren(t *testing.T) {
	self := &Process{Pid: 100, Cmdline: "ftop"}
	pager := &Process{Pid: 101, Cmdline: "less", parent: self}
	editor := &Process{Pid: 102, Cmdline: "Code", parent: pager}
	helper := &Process{Pid: 103, Cmdline: "ps", parent: self}

	self.children = []*Process{pager, helper}
	pager.children = []*Process{editor}

	processes := map[int]*Process{
		self.Pid:   self,
		pager.Pid:  pager,
		editor.Pid: editor,
		helper.Pid: helper,
	}

	removeSelfChildren(processes, self.Pid)

	_, helperFound := processes[helper.Pid]
	assert.Equal(t, false, helperFound)

	_, pagerFound := processes[pager.Pid]
	assert.Equal(t, true, pagerFound)

	_, editorFound := processes[editor.Pid]
	assert.Equal(t, true, editorFound)

	assert.SlicesEqual(t, self.children, []*Process{pager})
	assert.Equal(t, pager.parent, self)
	assert.Equal(t, editor.parent, pager)
}

func TestShouldHideSelfChild(t *testing.T) {
	assert.Equal(t, true, shouldHideSelfChild(&Process{Pid: 101, Cmdline: "ps"}))
	assert.Equal(t, true, shouldHideSelfChild(&Process{Pid: 102, Cmdline: "netstat"}))
	assert.Equal(t, true, shouldHideSelfChild(&Process{Pid: 103, Cmdline: "iostat"}))

	assert.Equal(t, false, shouldHideSelfChild(&Process{Pid: 104, Cmdline: "nano"}))
	assert.Equal(t, false, shouldHideSelfChild(&Process{Pid: 105, Cmdline: "Code"}))
}

func TestProcessSameAs_AcceptsOneSecondDifference(t *testing.T) {
	base := time.Date(2026, time.March, 15, 8, 51, 33, 0, time.Local)

	proc := &Process{Pid: 1234, startTime: base}
	withinTolerance := &Process{Pid: 1234, startTime: base.Add(SAME_PROCESS_STARTTIME_TOLERANCE)}
	tooFarAway := &Process{Pid: 1234, startTime: base.Add(SAME_PROCESS_STARTTIME_TOLERANCE + time.Millisecond)}
	otherPid := &Process{Pid: 1235, startTime: base.Add(1 * time.Second)}

	assert.Equal(t, proc.SameAs(withinTolerance), true)
	assert.Equal(t, proc.SameAs(tooFarAway), false)
	assert.Equal(t, proc.SameAs(otherPid), false)
}

func TestGetExecutableForPid_Self(t *testing.T) {
	executable, err := getExecutableForPid(os.Getpid())
	assert.Equal(t, err, nil)
	assert.Equal(t, strings.TrimSpace(executable) != "", true)
}

func TestProcessCommandLine_PreservesArgsOnInvalidCoalescingInput(t *testing.T) {
	process := &Process{
		Pid:     os.Getpid(),
		Cmdline: "/tmp/\x00 broken",
	}

	commandLine := process.DisplayCommandLine()
	assert.SlicesEqual(t, commandLine, []string{"/tmp/\x00", "broken"})
}

func TestProcessSameAs_ExactStartTimes(t *testing.T) {
	base := time.Date(2026, time.March, 15, 8, 51, 33, 0, time.Local)
	ticks := uint64(1000)
	sameTicks := uint64(1000)
	nextTick := uint64(1001)

	proc := &Process{Pid: 1234, startTime: base, startTicks: &ticks}

	// Setting the system clock moves the start time but not the ticks
	clockChanged := &Process{Pid: 1234, startTime: base.Add(time.Hour), startTicks: &sameTicks}
	assert.Equal(t, proc.SameAs(clockChanged), true)

	pidReused := &Process{Pid: 1234, startTime: base.Add(PROC_TICK), startTicks: &nextTick}
	assert.Equal(t, proc.SameAs(pidReused), false)

	otherPid := &Process{Pid: 1235, startTime: base, startTicks: &sameTicks}
	assert.Equal(t, proc.SameAs(otherPid), false)
}
