package timezone

import "time"

func in(name string) (time.Time, error) {
	zone, err := time.LoadLocation(name)
	return time.Unix(0, 0).In(zone), err
}
