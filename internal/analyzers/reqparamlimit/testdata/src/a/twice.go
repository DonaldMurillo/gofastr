package a

import "fmt"

func window(offset, limit, count int) int { return offset + limit + count }

// One call reports once, at its first limit-shaped argument.
func twoSinks(params map[string]any) int {
	limit := params["limit"].(int)
	return window(0, limit, limit) // want `reqparamlimit: request-sourced params\["limit"\] passed unclamped to window's "limit" parameter`
}

type sized int

func (s sized) String() string { return fmt.Sprint(int(s)) }

// A map of a non-empty interface is not the decoded-JSON shape.
func typedInterfaceMap(params map[string]fmt.Stringer) int {
	limit := params["limit"].(sized)
	return window(0, int(limit), 0)
}
