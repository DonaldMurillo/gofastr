package canvas

import (
	"strings"
)

// Call is one recorded drawing call.
type Call struct {
	// Name is the browser's name for the method or property, such as
	// "fillRect" or "lineWidth", or "fillCircles", "polyline", "label" or
	// "place".
	Name string
	// Args are its arguments: float64, string, bool, Color, *Gradient, Font,
	// ImageURL, []float64, LabelText or render.HTML.
	Args []any
}

// ImageURL is the src of an image a drawing uses.
type ImageURL string

// Record runs cfg.Draw and returns its calls, for a test or for drawing them
// somewhere other than a browser. It panics as Render does.
func Record(cfg Config) []Call {
	c := record(cfg)
	var calls []Call
	for at := 0; at < len(c.run); {
		name, kinds, _ := strings.Cut(c.ops.list[int(c.run[at])], " ")
		at++
		args := make([]any, len(kinds))
		for i, kind := range kinds {
			v := c.run[at]
			at++
			args[i] = v
			switch kind {
			case 'k':
				args[i] = v != 0
			case 's':
				args[i] = c.texts.list[int(v)]
			case 'c':
				args[i] = Color(c.colors.list[int(v)])
			case 'g':
				args[i] = c.gradients[int(v)]
			case 'f':
				args[i] = c.faces[int(v)]
			case 'i':
				args[i] = ImageURL(c.images.list[int(v)])
			case 'p':
				args[i] = c.columns[int(v)]
			case 'b':
				b := c.boxes[int(v)]
				args[i] = b.html
				if b.text != nil {
					args[i] = *b.text
				}
			case 'd':
				args[i] = c.run[at : at+int(v)]
				at += int(v)
			}
		}
		calls = append(calls, Call{Name: strings.TrimPrefix(name, "="), Args: args})
	}
	return calls
}
