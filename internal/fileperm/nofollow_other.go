//go:build !unix

package fileperm

const noFollow = 0

// OpenNonblock is the flag that keeps an open of a FIFO from waiting for its
// other end. It is zero where the platform has none.
const OpenNonblock = 0

func noFollowRefused(error) bool { return false }
