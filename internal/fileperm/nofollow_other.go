//go:build !unix

package fileperm

const noFollow = 0

func noFollowRefused(error) bool { return false }
