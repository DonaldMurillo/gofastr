package control

import (
	"errors"
	"strconv"
)

// ErrBadEventID refuses a resume cursor that is not a decimal event id.
var ErrBadEventID = errors.New("control: resume cursor must be a decimal event id")

// ParseEventID reads a client's resume cursor: "" means no resume, a decimal id resumes after it, anything else is ErrBadEventID.
func ParseEventID(raw string) (since uint64, resume bool, err error) {
	if raw == "" {
		return 0, false, nil
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, false, ErrBadEventID
	}
	return n, true, nil
}
