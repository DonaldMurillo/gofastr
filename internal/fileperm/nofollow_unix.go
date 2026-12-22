//go:build unix

package fileperm

import (
	"errors"
	"syscall"
)

const noFollow = syscall.O_NOFOLLOW

// OpenNonblock is the flag that keeps an open of a FIFO from waiting for its
// other end. It is zero where the platform has none.
const OpenNonblock = syscall.O_NONBLOCK

func noFollowRefused(err error) bool { return errors.Is(err, syscall.ELOOP) }
