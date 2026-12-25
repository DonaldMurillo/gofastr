package primitives

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"slices"
	"strings"
)

type commentSite struct {
	path string
	line int
	size int
}

type productionComments struct {
	total, internal int
	firstInternal   commentSite
	docs            []commentSite
}

func (l *linter) productionCommentLimit(e Enforcer) {
	limit, ok := l.countLimit(e)
	if !ok {
		return
	}
	counts, err := l.comments()
	if err != nil {
		l.errf(e.Line, "cannot inspect Go comments: %v", err)
		return
	}
	switch e.Kind {
	case KindMaxGoCommentLines:
		if counts.total > limit {
			l.errf(e.Line, "too many Go comment lines in production files (%d > %d)", counts.total, limit)
		}
	case KindMaxGoInternalCommentLines:
		if counts.internal > limit {
			first := counts.firstInternal
			l.errf(e.Line, "too many internal comment lines (%d > %d), starting at %s:%d. Put project rules in primitives/.", counts.internal, limit, first.path, first.line)
		}
	case KindMaxGoDocCommentLines:
		for _, doc := range counts.docs {
			if doc.size > limit {
				l.errf(e.Line, "%s:%d has too many doc comment lines (%d > %d)", doc.path, doc.line, doc.size, limit)
			}
		}
	}
}

func scanProductionComments(fsys fs.FS, directivePrefixes ...string) (productionComments, error) {
	var counts productionComments
	err := walkGoProse(fsys, func(path string) error {
		if strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".gen.go") || strings.HasSuffix(path, "_generated.go") {
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil || generatedSource(data) {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, data, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		counts.addFile(fset, file, directivePrefixes)
		return nil
	})
	return counts, err
}

func measureComment(fset *token.FileSet, group *ast.CommentGroup, directivePrefixes []string) commentSite {
	site := commentSite{}
	for _, comment := range group.List {
		if isDirectiveComment(comment.Text, directivePrefixes) {
			continue
		}
		if site.size == 0 {
			pos := fset.PositionFor(comment.Pos(), false)
			site.path, site.line = pos.Filename, pos.Line
		}
		site.size += 1 + strings.Count(comment.Text, "\n")
	}
	return site
}

func (c *productionComments) addFile(fset *token.FileSet, file *ast.File, directivePrefixes []string) {
	docs := exportedDocs(file)
	for _, group := range file.Comments {
		site := measureComment(fset, group, directivePrefixes)
		if site.size == 0 {
			continue
		}
		c.total += site.size
		if docs[group] {
			c.docs = append(c.docs, site)
		} else {
			if c.internal == 0 {
				c.firstInternal = site
			}
			c.internal += site.size
		}
	}
}

func exportedDocs(file *ast.File) map[*ast.CommentGroup]bool {
	docs := map[*ast.CommentGroup]bool{file.Doc: true}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name.IsExported() {
				docs[d.Doc] = true
			}
		case *ast.GenDecl:
			collectSpecDocs(d, docs)
		}
	}
	return docs
}

func collectSpecDocs(decl *ast.GenDecl, docs map[*ast.CommentGroup]bool) {
	for _, spec := range decl.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			if s.Name.IsExported() {
				docs[decl.Doc], docs[s.Doc] = true, true
				collectMemberDocs(s.Type, docs)
			}
		case *ast.ValueSpec:
			for i, name := range s.Names {
				if name.IsExported() {
					docs[decl.Doc], docs[s.Doc] = true, true
					collectMemberDocs(valueType(s, i), docs)
				}
			}
		}
	}
}

func valueType(s *ast.ValueSpec, i int) ast.Expr {
	if s.Type != nil || i >= len(s.Values) {
		return s.Type
	}
	expr := ast.Unparen(s.Values[i])
	if ref, ok := expr.(*ast.UnaryExpr); ok && ref.Op == token.AND {
		expr = ast.Unparen(ref.X)
	}
	if value, ok := expr.(*ast.CompositeLit); ok {
		return value.Type
	}
	return nil
}

func collectMemberDocs(expr ast.Expr, docs map[*ast.CommentGroup]bool) {
	switch t := ast.Unparen(expr).(type) {
	case *ast.StructType:
		collectFieldDocs(t.Fields, docs)
	case *ast.InterfaceType:
		collectFieldDocs(t.Methods, docs)
	case *ast.StarExpr:
		collectMemberDocs(t.X, docs)
	case *ast.ArrayType:
		collectMemberDocs(t.Elt, docs)
	case *ast.MapType:
		collectMemberDocs(t.Key, docs)
		collectMemberDocs(t.Value, docs)
	case *ast.ChanType:
		collectMemberDocs(t.Value, docs)
	case *ast.IndexExpr:
		collectMemberDocs(t.Index, docs)
	case *ast.IndexListExpr:
		for _, arg := range t.Indices {
			collectMemberDocs(arg, docs)
		}
	}
}

func collectFieldDocs(members *ast.FieldList, docs map[*ast.CommentGroup]bool) {
	for _, f := range members.List {
		if slices.ContainsFunc(f.Names, (*ast.Ident).IsExported) || len(f.Names) == 0 && exportedEmbedding(f.Type) {
			docs[f.Doc] = true
			collectMemberDocs(f.Type, docs)
		}
	}
}

func exportedEmbedding(expr ast.Expr) bool {
	switch t := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return t.IsExported()
	case *ast.SelectorExpr:
		return t.Sel.IsExported()
	case *ast.StarExpr:
		return exportedEmbedding(t.X)
	case *ast.IndexExpr:
		return exportedEmbedding(t.X)
	case *ast.IndexListExpr:
		return exportedEmbedding(t.X)
	}
	return false
}
