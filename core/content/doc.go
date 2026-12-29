// Package content is the document an editor's work is saved as: blocks of
// marked text that belong to no editor. A [Format] converts one editor's own
// data to a [Document] and back; [Document.HTML] renders it.
//
// The package draws no component and reads no request.
// framework/contentui renders a Document as a page and puts one in an
// entity field.
package content
