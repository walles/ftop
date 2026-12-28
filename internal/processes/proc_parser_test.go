package processes

import (
	"testing"
	"time"

	"github.com/walles/ftop/internal/assert"
)

var testProcSystemInfo = ProcSystemInfo{
	Now:           time.Date(2026, time.December, 28, 10, 31, 37, 0, time.UTC),
	Uptime:        2000 * time.Second,
	MemoryTotalKb: 1000000,
}

func TestParseProcFiles_HappyPath(t *testing.T) {
	proc, err := ParseProcFiles(ProcFiles{
		Stat: "17451 (bash) S 15640 17451 17451 0 -1 4194304 378 835 0 0 1234 56 1 2 20 0 1 0 122999 14036992 988 " +
			"18446744073709551615 107787732594688 107787733653921 140720477767072 0 0 0 65536 4 65536 1 0 0 17 2 0 0 0 0 0\n",
		Status: `Name:	bash
Umask:	0022
State:	S (sleeping)
Tgid:	17451
Pid:	17451
PPid:	15640
Uid:	1000	0	1000	1000
Gid:	1000	1000	1000	1000
VmHWM:	    8000 kB
VmRSS:	    5000 kB
Threads:	1
`,
		Cmdline: "/bin/bash\x00--login\x00",
	}, testProcSystemInfo)
	assert.Equal(t, err, nil)

	assert.Equal(t, proc.Pid, 17451)
	assert.Equal(t, proc.ppid, 15640)
	assert.Equal(t, proc.RssKb, 5000)
	assert.Equal(t, proc.Username, uidToUsername(0)) // Effective UID
	assert.Equal(t, proc.Cmdline, "/bin/bash --login")
	assert.Equal(t, proc.Command(), "bash")

	assert.Equal(t, *proc.CpuTime, 12900*time.Millisecond)
	assert.Equal(t, *proc.CpuTimeTotal, 12900*time.Millisecond)

	// Uptime minus 1229.99s
	age := 770*time.Second + 10*time.Millisecond
	assert.Equal(t, proc.startTime, testProcSystemInfo.Now.Add(-age))

	assert.Equal(t, *proc.startTicks, uint64(122999))

	assert.Equal(t, *proc.cpuPercent, 100.0*12.9/770.01)
	assert.Equal(t, *proc.memoryPercent, 0.5)
}

func TestParseProcFiles_KernelThread(t *testing.T) {
	proc, err := ParseProcFiles(ProcFiles{
		Stat:   "9 (kworker/0:0H-events_highpri) I 2 0 0 0 -1 69238880 0 0 0 0 0 3 0 0 0 -20 1 0 4 0 0",
		Status: "Name:	kworker/0:0H-events_highpri\nUid:	0	0	0	0\n",
	}, testProcSystemInfo)
	assert.Equal(t, err, nil)

	assert.Equal(t, proc.Cmdline, "[kworker/0:0H-events_highpri]")
	assert.Equal(t, proc.RssKb, 0)
	assert.Equal(t, *proc.CpuTime, 30*time.Millisecond)
}

func TestParseProcFiles_Zombie(t *testing.T) {
	proc, err := ParseProcFiles(ProcFiles{
		Stat:   "33121 (true) Z 33118 33118 33078 0 -1 4227084 0 0 0 0 0 0 0 0 20 0 1 0 150000 0 0",
		Status: "Name:	true\nUid:	1000	1000	1000	1000\n",
	}, testProcSystemInfo)
	assert.Equal(t, err, nil)

	assert.Equal(t, proc.Cmdline, "[true] <defunct>")
}

// Processes started after we checked the uptime have a negative age
func TestParseProcFiles_StartedAfterSnapshot(t *testing.T) {
	proc, err := ParseProcFiles(ProcFiles{
		Stat:    "123 (new) R 1 0 0 0 -1 0 0 0 0 0 1 0 0 0 20 0 1 0 200001 0 0",
		Status:  "Uid:	0	0	0	0\n",
		Cmdline: "new\x00",
	}, testProcSystemInfo)
	assert.Equal(t, err, nil)

	assert.Equal(t, proc.startTime, testProcSystemInfo.Now.Add(10*time.Millisecond))
	assert.Equal(t, *proc.cpuPercent, 0.0)
}

func TestParseProcStat_NameWithParenthesesAndSpaces(t *testing.T) {
	stat, err := parseProcStat("123 (a) R 7 (b) S 42 0 0 0 -1 0 0 0 0 0 1 2 0 0 20 0 1 0 99 0 0")
	assert.Equal(t, err, nil)

	assert.Equal(t, stat.pid, 123)
	assert.Equal(t, stat.name, "a) R 7 (b")
	assert.Equal(t, stat.state, "S")
	assert.Equal(t, stat.ppid, 42)
	assert.Equal(t, stat.cpuTime, 30*time.Millisecond)
	assert.Equal(t, stat.startTicks, uint64(99))
}

func TestParseProcFiles_Malformed(t *testing.T) {
	const goodStat = "123 (x) R 1 0 0 0 -1 0 0 0 0 0 1 0 0 0 20 0 1 0 99 0 0"
	const goodStatus = "Uid:	0	0	0	0\n"

	for _, files := range []ProcFiles{
		{Stat: "", Status: goodStatus},
		{Stat: "123 no name", Status: goodStatus},
		{Stat: "123 (x) R 1", Status: goodStatus},
		{Stat: goodStat, Status: ""},
		{Stat: goodStat, Status: "Uid:	0\n"},
		{Stat: goodStat, Status: goodStatus + "VmRSS:	many kB\n"},
	} {
		_, err := ParseProcFiles(files, testProcSystemInfo)
		if err == nil {
			t.Errorf("Expected an error for %+v", files)
		}
	}
}

func TestProcCmdlineToString(t *testing.T) {
	stat := &procStat{name: "na\x1bme", state: "S"}

	assert.Equal(t, procCmdlineToString("a\x00b c\x00", stat), "a b c")

	// Some processes overwrite their command lines, leaving no NUL or many
	assert.Equal(t, procCmdlineToString("nginx: worker process", stat), "nginx: worker process")
	assert.Equal(t, procCmdlineToString("sshd: johan\x00\x00\x00\x00", stat), "sshd: johan")

	// Empty arguments in the middle
	assert.Equal(t, procCmdlineToString("a\x00\x00b\x00", stat), "a  b")

	// No escape sequences on our users' screens, but international characters
	// are fine
	assert.Equal(t, procCmdlineToString("a\x1b[1m\tb\nc\xffd\x00", stat), "a?[1m?b c?d")
	assert.Equal(t, procCmdlineToString("less\x00smörgåsbord.txt\x00", stat), "less smörgåsbord.txt")

	assert.Equal(t, procCmdlineToString("", stat), "[na?me]")
	assert.Equal(t, procCmdlineToString("\x00\x00", stat), "[na?me]")
}
