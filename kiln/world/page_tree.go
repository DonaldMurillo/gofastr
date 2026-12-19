package world

import "github.com/DonaldMurillo/gofastr/core-ui/node"

// ClonePage returns a deep copy of p.
func ClonePage(p *Page) *Page {
	if p == nil {
		return nil
	}
	out := *p
	if p.Layout != nil {
		layoutCopy := *p.Layout
		out.Layout = &layoutCopy
	}
	out.Tree = node.CloneNode(p.Tree)
	return &out
}
