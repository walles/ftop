package processes

import (
	"strings"
	"testing"
	"time"

	"github.com/walles/ftop/internal/assert"
)

var testProcSystemInfo = procSystemInfo{
	Now:           time.Date(2026, time.December, 28, 10, 31, 37, 0, time.UTC),
	Uptime:        2000 * time.Second,
	MemoryTotalKb: 1000000,
}

func TestParseProcFiles_HappyPath(t *testing.T) {
	proc, err := parseProcFiles(procFiles{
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
	proc, err := parseProcFiles(procFiles{
		Stat:   "9 (kworker/0:0H-events_highpri) I 2 0 0 0 -1 69238880 0 0 0 0 0 3 0 0 0 -20 1 0 4 0 0",
		Status: "Name:	kworker/0:0H-events_highpri\nUid:	0	0	0	0\n",
	}, testProcSystemInfo)
	assert.Equal(t, err, nil)

	assert.Equal(t, proc.Cmdline, "[kworker/0:0H-events_highpri]")
	assert.Equal(t, proc.RssKb, 0)
	assert.Equal(t, *proc.CpuTime, 30*time.Millisecond)
}

func TestParseProcFiles_Zombie(t *testing.T) {
	proc, err := parseProcFiles(procFiles{
		Stat:   "33121 (true) Z 33118 33118 33078 0 -1 4227084 0 0 0 0 0 0 0 0 20 0 1 0 150000 0 0",
		Status: "Name:	true\nUid:	1000	1000	1000	1000\n",
	}, testProcSystemInfo)
	assert.Equal(t, err, nil)

	assert.Equal(t, proc.Cmdline, "[true] <defunct>")
}

// Processes started after we checked the uptime have a negative age
func TestParseProcFiles_StartedAfterSnapshot(t *testing.T) {
	proc, err := parseProcFiles(procFiles{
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

	for _, files := range []procFiles{
		{Stat: "", Status: goodStatus},
		{Stat: "123 no name", Status: goodStatus},
		{Stat: "123 (x) R 1", Status: goodStatus},
		{Stat: goodStat, Status: ""},
		{Stat: goodStat, Status: "Uid:	0\n"},
		{Stat: goodStat, Status: goodStatus + "VmRSS:	many kB\n"},
	} {
		_, err := parseProcFiles(files, testProcSystemInfo)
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

func TestProcCmdlineToArgs(t *testing.T) {
	assert.SlicesEqual(t, procCmdlineToArgs("a\x00b c\x00"), []string{"a", "b c"})

	// Empty arguments are arguments too
	assert.SlicesEqual(t, procCmdlineToArgs("a\x00\x00b\x00\x00"), []string{"a", "", "b", ""})

	// No escape sequences on our users' screens
	assert.SlicesEqual(t, procCmdlineToArgs("a\x1b[1m\x00b\nc\x00"), []string{"a?[1m", "b c"})

	// These need splitting, or have nothing to split
	for _, cmdline := range []string{
		"",
		"\x00\x00",
		"bash\x00",
		"nginx: worker process",
		"sshd: johan\x00\x00\x00\x00",
	} {
		if args := procCmdlineToArgs(cmdline); args != nil {
			t.Errorf("Expected nil for <%q>, got %q", cmdline, args)
		}
	}
}

func procFromCmdline(t *testing.T, cmdline string) *Process {
	proc, err := parseProcFiles(procFiles{
		Stat:    "123 (x) S 1 0 0 0 -1 0 0 0 0 0 1 0 0 0 20 0 1 0 99 0 0",
		Status:  "Uid:	0	0	0	0\n",
		Cmdline: cmdline,
	}, testProcSystemInfo)
	assert.Equal(t, err, nil)
	return proc
}

// None of these paths exist, so guessing where the arguments start and end would
// get them wrong
func TestParseProcFiles_KeepsArguments(t *testing.T) {
	proc := procFromCmdline(t, "/no such/my tool\x00--name\x00a b\x00\x00")

	assert.SlicesEqual(t, proc.DisplayCommandLine(), []string{"/no such/my tool", "--name", "a b", ""})
	assert.Equal(t, proc.Command(), "my tool")
}

func TestParseProcFiles_Commands(t *testing.T) {
	for cmdline, expected := range map[string]string{
		"python3\x00/no such/my script.py\x00arg\x00":          "my script.py",
		"sudo\x00/no such/my tool\x00":                         "sudo my tool",
		"nginx: worker process\x00\x00\x00":                    "nginx:",
		"sh\x00-c\x00cd /no-such && echo hello\x00":            "echo",
		"sh\x00-c\x00\n  cd /no-such &&\n  /bin/echo hi\n\x00": "echo",
		"sh\x00-c\x00which minikube\x00":                       "which minikube",
		"sh\x00-c\x00\x00name\x00":                             "sh",
		"sudo\x00sh\x00-c\x00git status\x00":                   "sudo git status",
	} {
		assert.Equal(t, procFromCmdline(t, cmdline).Command(), expected)
	}
}

// Finding the command name involves dropping arguments and login shell dashes
func TestParseProcFiles_CommandLeavesArgumentsAlone(t *testing.T) {
	for _, args := range [][]string{
		{"-bash", "-l", "hello.sh"},
		{"terraform", "-chdir=dev", "apply", "-auto-approve"},
	} {
		proc := procFromCmdline(t, strings.Join(args, "\x00")+"\x00")
		_ = proc.Command()
		assert.SlicesEqual(t, proc.DisplayCommandLine(), args)
	}
}

// Create one process with exact arguments, like from /proc, and one where we
// have to guess them, like from ps
func procAndPsProcesses(t *testing.T, args []string) (fromProc *Process, fromPs *Process) {
	fromProc = procFromCmdline(t, strings.Join(args, "\x00")+"\x00")
	fromPs = &Process{Pid: 123, Cmdline: strings.Join(args, " ")}
	return fromProc, fromPs
}

func TestGuessedArgumentsMatchExactOnes(t *testing.T) {
	for _, testCase := range []struct {
		args    []string
		command string
	}{
		{[]string{"sh", "-c", "cd /no-such && echo hello"}, "echo"},
		{[]string{"sudo", "sh", "-c", "git status"}, "sudo git status"},
		{[]string{"/bin/bash", "-c", "which minikube"}, "which minikube"},
		{[]string{"git", "-c", "a=b", "status"}, "git status"},
		{[]string{"python3", "/no-such/script.py", "arg"}, "script.py"},
	} {
		fromProc, fromPs := procAndPsProcesses(t, testCase.args)

		assert.Equal(t, fromProc.Command(), testCase.command)
		assert.Equal(t, fromPs.Command(), testCase.command)

		assert.SlicesEqual(t, fromProc.DisplayCommandLine(), testCase.args)
		assert.SlicesEqual(t, fromPs.DisplayCommandLine(), testCase.args)
	}
}

// ps doesn't say where the shell code ends
func TestGuessedArgumentsAfterShellCode(t *testing.T) {
	args := []string{"sh", "-c", `/no-such/foo "$1"`, "name", "arg"}
	fromProc, fromPs := procAndPsProcesses(t, args)

	assert.Equal(t, fromProc.Command(), "foo")
	assert.Equal(t, fromPs.Command(), "foo")

	assert.SlicesEqual(t, fromProc.DisplayCommandLine(), args)
	assert.SlicesEqual(t, fromPs.DisplayCommandLine(), []string{"sh", "-c", `/no-such/foo "$1" name arg`})
}

// The value of -Djdk.java.options is a list of options. Based on a Maven daemon
// command line.
func TestJdkJavaOptions(t *testing.T) {
	args := []string{
		"/usr/lib/jvm/java-24/bin/java",
		"-classpath",
		"/no-such/plexus-classworlds-2.8.0.jar",
		"-Djdk.java.options=--add-opens java.base/java.io=ALL-UNNAMED --add-opens java.base/java.lang=ALL-UNNAMED",
		"-Dmvnd.noDaemon=false",
		"org.codehaus.plexus.classworlds.launcher.Launcher",
	}
	fromProc, fromPs := procAndPsProcesses(t, args)

	assert.Equal(t, fromProc.Command(), "Launcher")
	assert.Equal(t, fromPs.Command(), "Launcher")
}
