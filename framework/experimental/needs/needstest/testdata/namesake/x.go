package namesake

import "time"

type delivery struct {
	Local bool
	At    time.Time
}

func local(d delivery) bool { return d.Local }
