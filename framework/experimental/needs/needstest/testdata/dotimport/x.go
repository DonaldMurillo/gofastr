package dotimport

import . "time"

func here(t Time) Time { return t.In(Local) }
