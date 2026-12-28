package processes

import (
	"regexp"
	"slices"
)

const launchRootFallbackCommand = "init"
const launchMissingParentCommand = "..."

// The root of the process tree always has PID 1. Because UNIX.
const initProcessPid = 1

// Matches "[kworker/u64:12-kcryptd-252:1-1]" and "[kworker/0:1H+events]", with
// everything before the activity in the first group.
//
// Rescuers, like "[kworker/R-nvme-wq]", don't match. They are named after their
// work queues.
var kernelWorkerWithActivity = regexp.MustCompile(`^(\[kworker/u?[0-9]+:[0-9]+[A-Z]*)[-+].*\]$`)

// Tracks processes launched while ftop is running. Will be rendered as a tree,
// with counts per node. Each node in the tree has a command name, a launch
// count and a list of child nodes.
type LaunchNode struct {
	Command     string
	LaunchCount int
	Children    []*LaunchNode
}

// Keep launch counts tree up to date.
func updateLaunches(root *LaunchNode, matching ProcessMatching) *LaunchNode {
	for _, proc := range matching.New {
		// This process was launched since last update
		root = incrementLaunchCount(root, proc)
	}

	return root
}

// Kernel workers change names depending on what they are doing. The same worker
// can be "[kworker/u64:15-kcryptd-252:1-1]" one moment and
// "[kworker/u64:15-events_unbound]" the next. Call it "[kworker/u64:15]", the
// rest has nothing to do with what was launched.
func launchName(process *Process) string {
	return kernelWorkerWithActivity.ReplaceAllString(process.Command(), "$1]")
}

func incrementLaunchCount(root *LaunchNode, newlyLaunched *Process) *LaunchNode {
	// Compute a parent chain like "init -> sshd -> bash"
	ancestry := []*Process{}
	for process := newlyLaunched; process != nil; process = process.parent {
		ancestry = append([]*Process{process}, ancestry...)
	}
	if len(ancestry) == 0 {
		return root
	}

	commands := make([]string, 0, len(ancestry))
	for _, process := range ancestry {
		commands = append(commands, launchName(process))
	}

	rootCommand := launchRootFallbackCommand
	if ancestry[0].Pid == initProcessPid {
		rootCommand = ancestry[0].Command()
	} else {
		if root != nil {
			rootCommand = root.Command
		}

		prefix := []string{rootCommand, launchMissingParentCommand}
		commands = append(prefix, commands...)
	}

	if len(commands) > 0 {
		commands[0] = rootCommand
	}

	// Ensure we have a root. If root is nil, create it from ancestry[0].
	if root == nil {
		root = &LaunchNode{Command: commands[0]}
	}
	if root.Command != commands[0] {
		if root.Command == launchRootFallbackCommand {
			root.Command = commands[0]
		}

		if root.Command != commands[0] {
			oldRoot := root
			root = &LaunchNode{Command: commands[0]}
			root.Children = append(root.Children, &LaunchNode{
				Command:  launchMissingParentCommand,
				Children: []*LaunchNode{oldRoot},
			})
		}
	}

	node := root

	// Skip the root, it just got special treatment above ^
	for _, cmd := range commands[1:] {
		// find child matching command
		idx := slices.IndexFunc(node.Children, func(c *LaunchNode) bool {
			return c.Command == cmd
		})

		var child *LaunchNode
		if idx >= 0 {
			child = node.Children[idx]
		} else {
			child = &LaunchNode{Command: cmd}
			node.Children = append(node.Children, child)
		}

		node = child
	}

	// Increment the launch count on the leaf node
	node.LaunchCount++

	return root
}
