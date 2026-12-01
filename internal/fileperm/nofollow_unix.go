//go:build unix

package fileperm

import (
	"errors"
	"syscall"
)

const noFollow = syscall.O_NOFOLLOW

func noFollowRefused(err error) bool { return errors.Is(err, syscall.ELOOP) }
