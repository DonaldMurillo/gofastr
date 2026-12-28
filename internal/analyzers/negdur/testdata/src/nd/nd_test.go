package nd

import "time"

func defaultInTest(d time.Duration) time.Duration {
	if d <= 0 {
		d = time.Hour
	}
	return d
}
