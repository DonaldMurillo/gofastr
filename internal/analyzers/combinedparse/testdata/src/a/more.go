package a

import (
	"os/exec"
	"regexp"
	"strings"
)

var versionRE = regexp.MustCompile(`v\d+`)

func regexpParse() string {
	out, _ := exec.Command("tool").CombinedOutput()
	return versionRE.FindString(string(out)) // want `FindString reads the merged stdout and stderr`
}

// loopCarried: last takes the merged output on the second iteration.
func loopCarried() []string {
	var last, cur []byte
	for i := 0; i < 2; i++ {
		last = cur
		cur, _ = exec.Command("tool").CombinedOutput()
	}
	return strings.Fields(string(last)) // want `Fields reads the merged stdout and stderr`
}

// closureReturn: the literal's own string result is a value, whatever
// the enclosing function returns.
func closureReturn() error {
	out, _ := exec.Command("tool").CombinedOutput()
	get := func() string {
		return string(out) // want `merged stdout and stderr returned as a value`
	}
	_ = get
	return nil
}
