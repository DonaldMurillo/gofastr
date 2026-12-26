package staticbanner

import "context"

var Render func(ctx context.Context, title, body, dismissID string) string
