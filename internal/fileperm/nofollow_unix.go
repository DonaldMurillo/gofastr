//go:build unix

package fileperm

import "syscall"

const noFollow = syscall.O_NOFOLLOW
