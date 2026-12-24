package timezone

import clock "time"

func here(t clock.Time) clock.Time { return t.In(clock.Local) }
