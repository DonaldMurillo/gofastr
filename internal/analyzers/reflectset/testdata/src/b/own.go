package b

// A type with its own Field and Set methods is not reflect.Value.
type grid struct{ cells []cell }

type cell struct{ v string }

func (g grid) Field(i int) *cell { return &g.cells[i] }

func (c *cell) Set(v string) { c.v = v }

func fill(g grid, i int) {
	g.Field(i).Set("x")
}
