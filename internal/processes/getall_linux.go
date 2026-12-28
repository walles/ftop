package processes

func getAllForPlatform() (map[int]*Process, error) {
	return GetAllFromPs()
}
