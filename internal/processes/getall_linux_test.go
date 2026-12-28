package processes

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/walles/ftop/internal/assert"
)

// ps prints question marks or dots for everything that isn't printable ASCII,
// one per byte. We keep more than that.
var nonAsciiReplacements = regexp.MustCompile(`[^ -~]+|[.?]+`)

// Kernel workers get renamed all the time, depending on what they are up to:
// "[kworker/0:0H-events_highpri]"
var kernelWorkerActivity = regexp.MustCompile(`^(\[kworker/[^-+\]]+).*`)

func comparableCmdline(cmdline string) string {
	cmdline = kernelWorkerActivity.ReplaceAllString(cmdline, "$1]")
	cmdline = nonAsciiReplacements.ReplaceAllString(cmdline, "?")
	cmdline = regexp.MustCompile(`\?+`).ReplaceAllString(cmdline, "?")
	return strings.TrimRight(cmdline, " ")
}

func startForTest(t *testing.T, cmd *exec.Cmd) int {
	assert.Equal(t, cmd.Start(), nil)
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// Describe how ps differs from two /proc snapshots, one from before running ps
// and one from after. Things that changed between those two are not compared.
func describeDifferences(before, ps, after *Process) []string {
	differences := []string{}
	report := func(what string, psValue, procValue any) {
		differences = append(differences, fmt.Sprintf("PID %d %s: ps says <%v>, /proc says <%v>",
			ps.Pid, what, psValue, procValue))
	}

	if before.ppid == after.ppid && ps.ppid != after.ppid {
		report("PPID", ps.ppid, after.ppid)
	}

	if before.Username == after.Username && ps.Username != after.Username {
		report("user", ps.Username, after.Username)
	}

	if before.Cmdline == after.Cmdline && comparableCmdline(ps.Cmdline) != comparableCmdline(after.Cmdline) {
		report("command line", ps.Cmdline, after.Cmdline)
	}

	if before.RssKb == after.RssKb && math.Abs(float64(ps.RssKb-after.RssKb)) > 1024+0.1*float64(after.RssKb) {
		report("RSS", ps.RssKb, after.RssKb)
	}

	if math.Abs(*ps.memoryPercent-*after.memoryPercent) > 0.2 && before.RssKb == after.RssKb {
		report("memory percent", *ps.memoryPercent, *after.memoryPercent)
	}

	// ps drops the decimals
	if *ps.CpuTime < before.CpuTime.Truncate(time.Second) || *ps.CpuTime > *after.CpuTime {
		report("CPU time", *ps.CpuTime, *after.CpuTime)
	}

	if ps.startTime.Sub(after.startTime).Abs() > SAME_PROCESS_STARTTIME_TOLERANCE {
		report("start time", ps.startTime, after.startTime)
	}

	// With a low age, the whole seconds ps deals with make too much of a
	// difference
	if time.Since(after.startTime) > time.Minute {
		tolerance := 1.0 + 0.05**after.cpuPercent
		if math.Abs(*ps.cpuPercent-*after.cpuPercent) > tolerance {
			report("CPU percent", *ps.cpuPercent, *after.cpuPercent)
		}
	}

	return differences
}

func TestGetAllFromProc_AgreesWithPs(t *testing.T) {
	zombiePid := startForTest(t, exec.Command("true"))
	oddPid := startForTest(t, exec.Command("sh", "-c", "sleep 60; true", "två\tord", "", "\x1b[1m", ""))

	// Processes come and go and change while we are looking. Actual bugs will be
	// there every time.
	const attempts = 5
	var differences []string
	for range attempts {
		differences = nil

		// Let the processes above get where they are going
		time.Sleep(100 * time.Millisecond)

		before, err := GetAllFromProc()
		assert.Equal(t, err, nil)
		ps, err := GetAllFromPs()
		assert.Equal(t, err, nil)
		after, err := GetAllFromProc()
		assert.Equal(t, err, nil)

		for _, pid := range []int{1, os.Getpid(), zombiePid, oddPid} {
			for source, procs := range map[string]map[int]*Process{"/proc": after, "ps": ps} {
				if _, found := procs[pid]; !found {
					t.Fatalf("PID %d not found by %s", pid, source)
				}
			}
		}

		for pid, afterProc := range after {
			beforeProc, found := before[pid]
			if !found {
				continue
			}

			psProc, found := ps[pid]
			if !found {
				differences = append(differences, fmt.Sprintf("PID %d missing from ps: %s", pid, afterProc.Cmdline))
				continue
			}

			differences = append(differences, describeDifferences(beforeProc, psProc, afterProc)...)
		}

		for pid, psProc := range ps {
			_, foundBefore := before[pid]
			_, foundAfter := after[pid]
			isPsItself := psProc.ppid == os.Getpid() && strings.HasPrefix(psProc.Cmdline, "/bin/ps ")
			if !foundBefore && !foundAfter && !isPsItself {
				differences = append(differences, fmt.Sprintf("PID %d missing from /proc: %s", pid, psProc.Cmdline))
			}
		}

		if len(differences) == 0 {
			break
		}
	}

	for _, difference := range differences {
		t.Error(difference)
	}
}

// ps only does whole seconds
func TestGetAllFromProc_SubSecondCpuTime(t *testing.T) {
	const burn = 300 * time.Millisecond

	getCpuTime := func() time.Duration {
		procs, err := GetAllFromProc()
		assert.Equal(t, err, nil)
		return *procs[os.Getpid()].CpuTime
	}

	t0 := getCpuTime()
	deadline := time.Now().Add(20 * time.Second)
	for getCpuTime()-t0 < burn {
		if time.Now().After(deadline) {
			t.Fatal("Our own CPU time isn't increasing")
		}
	}

	increase := getCpuTime() - t0
	if increase >= time.Second {
		t.Errorf("CPU time went up by %s, expected a sub-second increase", increase)
	}
}

func BenchmarkGetAllFromProc(b *testing.B) {
	for b.Loop() {
		if _, err := GetAllFromProc(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetAllFromPs(b *testing.B) {
	for b.Loop() {
		if _, err := GetAllFromPs(); err != nil {
			b.Fatal(err)
		}
	}
}
