//go:build !linux

package processes

// Only used on Linux, but tested everywhere. This keeps the linter from
// complaining.
var _ = parseProcFiles

func getAllForPlatform() (map[int]*Process, error) {
	return getAllFromPs()
}
