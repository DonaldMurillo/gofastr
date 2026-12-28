package more

import "strings"

func inTest(m map[string]int, sb *strings.Builder) {
	for k := range m {
		sb.WriteString(k)
	}
}
