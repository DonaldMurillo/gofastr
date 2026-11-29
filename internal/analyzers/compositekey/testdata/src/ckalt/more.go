package ckalt

import "fmt"

// DEL is a control character too.
func delJoined(m map[string]int, a, b string) {
	m[a+"\x7f"+b] = 1 // want `this concatenation joins parts with the "\\x7f" separator into a key`
}

// A fmt.Sprint(len(a)) prefix pins the boundary.
func sprintPrefixed(m map[string]int, a, b string) {
	m[fmt.Sprint(len(a))+"\x00"+a+b] = 1
}

// A helper with work before its return is not followed.
func loggedKey(a, b string) string {
	println(a)
	return a + "\x00" + b
}

func useLogged(m map[string]int, a, b string) {
	m[loggedKey(a, b)] = 1
}
