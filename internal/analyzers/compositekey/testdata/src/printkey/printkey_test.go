package printkey

import "fmt"

// A test may key by a pointer print: quiet.
func (p *pool) countInTest(c *Conn) {
	p.conns[fmt.Sprintf("%v", c)]++
}
