package processes

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func getAllForPlatform() (map[int]*Process, error) {
	return GetAllFromProc()
}

// List all processes by reading /proc, keyed by PID. Parents and children are
// not filled in, GetAll() does that.
func GetAllFromProc() (map[int]*Process, error) {
	system, err := getProcSystemInfo()
	if err != nil {
		return nil, err
	}

	procDir, err := os.Open("/proc")
	if err != nil {
		return nil, fmt.Errorf("failed to open /proc: %w", err)
	}
	names, err := procDir.Readdirnames(-1)
	_ = procDir.Close()
	if err != nil {
		return nil, fmt.Errorf("failed to list /proc: %w", err)
	}

	processes := make(map[int]*Process, len(names))
	for _, name := range names {
		if _, err := strconv.Atoi(name); err != nil {
			// Not a process
			continue
		}

		files, err := readProcFiles(filepath.Join("/proc", name))
		if isProcessUnavailable(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read process %s: %w", name, err)
		}

		proc, err := ParseProcFiles(files, system)
		if err != nil {
			return nil, fmt.Errorf("failed to parse process %s: %w", name, err)
		}
		processes[proc.Pid] = proc
	}

	if len(processes) == 0 {
		return nil, fmt.Errorf("no processes found in /proc")
	}

	return processes, nil
}

// True if the process exited while we were looking at it, or if /proc is
// mounted with hidepid and the process is somebody else's.
func isProcessUnavailable(err error) bool {
	return errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, syscall.ESRCH) ||
		errors.Is(err, fs.ErrPermission)
}

func readProcFiles(dir string) (ProcFiles, error) {
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return ProcFiles{}, err
	}

	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return ProcFiles{}, err
	}

	cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	if err != nil {
		return ProcFiles{}, err
	}

	return ProcFiles{
		Stat:    string(stat),
		Status:  string(status),
		Cmdline: string(cmdline),
	}, nil
}

func getProcSystemInfo() (ProcSystemInfo, error) {
	// Process start times in /proc are relative to this clock
	var uptime unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &uptime); err != nil {
		return ProcSystemInfo{}, fmt.Errorf("failed to get uptime: %w", err)
	}
	now := time.Now()

	var sysinfo unix.Sysinfo_t
	if err := unix.Sysinfo(&sysinfo); err != nil {
		return ProcSystemInfo{}, fmt.Errorf("failed to get memory size: %w", err)
	}

	return ProcSystemInfo{
		Now:           now,
		Uptime:        time.Duration(uptime.Nano()),
		MemoryTotalKb: uint64(sysinfo.Totalram) * uint64(sysinfo.Unit) / 1024,
	}, nil
}
