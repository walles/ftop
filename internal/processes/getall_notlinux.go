//go:build !linux

package processes

func getAllForPlatform() (map[int]*Process, error) {
	return GetAllFromPs()
}
