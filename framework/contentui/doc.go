// Package contentui is what an app does with a [content.Document]: the
// blocks its authors may use, written in Go, how each is drawn on a page,
// and the entity field that stores one from whichever editor the app picks.
//
//	var article = contentui.New(contentui.Config{Blocks: []contentui.Block{{
//		Name:   "product_card",
//		Fields: []schema.Field{{Name: "sku", Type: schema.String, Required: true}},
//		Render: func(c contentui.Context) (render.HTML, error) { return productCard(c.Ctx, c.String("sku")) },
//	}}})
//
// A page draws a document with [Set.Render]. An entity stores one in a
// schema.JSON field that [Field.Attach] and [Field.Kind] connect.
package contentui
