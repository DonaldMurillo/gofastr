package timezone

import "time"

func in(name string) (time.Time, error) {
	zone, err := time.LoadLocation(name)
	return time.Unix(0, 0).In(zone), err
}

func here(t time.Time) time.Time { return t.In(time.Local) }
