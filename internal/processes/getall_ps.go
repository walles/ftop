package processes

import (
	"fmt"
	"time"

	"github.com/walles/ftop/internal/util"
)

// List all processes by asking ps, keyed by PID. Parents and children are not
// filled in, GetAll() does that.
//
// Works on all platforms, but not all of them use it, see getAllForPlatform().
// Exported to keep the linter from calling it unused on the ones that don't.
func GetAllFromPs() (map[int]*Process, error) {
	command := []string{
		"/bin/ps",
		"-ax",
		"-o",
		"pid=,ppid=,rss=,etime=,uid=,pcpu=,time=,%mem=,command=",
	}

	processes := make(map[int]*Process, 0)

	startedAt := time.Now()
	err := util.Exec(command, func(line string) error {
		proc, err := psLineToProcess(line, startedAt)
		if err != nil {
			return err
		}

		processes[proc.Pid] = proc
		return nil
	})

	if err != nil {
		return nil, fmt.Errorf("failed to get process list: %v", err)
	}

	if time.Since(startedAt) > MAX_PS_DURATION {
		return nil, timeAnomalyError(fmt.Errorf("ps command took %s, max allowed is %s",
			util.FormatDuration(time.Since(startedAt)),
			util.FormatDuration(MAX_PS_DURATION)))
	}

	return processes, nil
}
