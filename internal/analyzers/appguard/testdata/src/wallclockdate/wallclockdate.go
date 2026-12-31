package wallclockdate

import "time"

func badDates() (string, time.Weekday, time.Time) {
	day := time.Now().Format("2006-01-02")          // want "host's local timezone"
	wd := time.Now().Weekday()                      // want "host's local timezone"
	midnight := time.Now().Truncate(24 * time.Hour) // want "truncates to UTC midnight"
	return day, wd, midnight
}

func goodDates(loc *time.Location) (string, time.Weekday, string) {
	day := time.Now().UTC().Format("2006-01-02")
	wd := time.Now().In(loc).Weekday()
	stamp := time.Now().Format(time.RFC3339)
	return day, wd, stamp
}
