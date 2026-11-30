package procalive

// Identity names one process by its pid and the OS's raw start value,
// zero when it could not be read.
type Identity struct {
	PID   int
	Start uint64
}

// Identify reads pid's start value; call it while pid is known to be the
// process you mean.
func Identify(pid int) Identity {
	if pid <= 0 {
		return Identity{PID: pid}
	}
	return Identity{PID: pid, Start: readStart(pid)}
}

var readStart = startTime

// Alive reports whether the process id names is still running.
func (id Identity) Alive() bool {
	if !Alive(id.PID) {
		return false
	}
	if id.Start == 0 {
		return true
	}
	now := readStart(id.PID)
	return now == 0 || now == id.Start
}
