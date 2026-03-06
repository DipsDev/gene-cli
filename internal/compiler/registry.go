package compiler

import "go/ast"

// Registry is the single place to register new compiler behaviour.
// Adding a preamble transform or a tag handler never requires touching
// parser.go or codegen.go.
type Registry struct {
	// PreambleTransforms are applied to every statement in a GeneFunc
	// preamble. They run in order; the first match wins per call site.
	PreambleTransforms []PreambleTransform

	// TagHandlers map a Gene tag name to the Go constructor it calls.
	// If no handler is registered for a tag, the default is
	// elements.New<Tag>().
	TagHandlers map[string]TagHandler
}

// PreambleTransform matches a call expression and rewrites it.
// Both Match and Apply receive real go/ast nodes — no string scanning.
type PreambleTransform struct {
	// Name is used only for debug output.
	Name string

	// Match returns true when this transform applies to the given selector.
	// A selector is the `pkg.Func` part of a call like `gene.Value(...)`.
	Match func(sel *ast.SelectorExpr) bool

	// Apply returns the rewritten call. renderer is the ast.Expr for the
	// injected renderer parameter (e.g. ast.NewIdent("renderer")).
	Apply func(call *ast.CallExpr, renderer ast.Expr) *ast.CallExpr
}

// TagHandler describes how to construct an element for a given Gene tag.
type TagHandler struct {
	Pkg  string // e.g. "elements"
	Func string // e.g. "NewDiv"
}

// DefaultRegistry returns a Registry pre-loaded with all built-in rules.
func DefaultRegistry() *Registry {
	return &Registry{
		PreambleTransforms: defaultTransforms,
		TagHandlers: map[string]TagHandler{
			"Div":  {Pkg: "elements", Func: "NewDiv"},
			"Text": {Pkg: "elements", Func: "NewText"},
			"Span": {Pkg: "elements", Func: "NewSpan"},
		},
	}
}

// ── transform application ─────────────────────────────────────────────────

// ApplyToStmts walks a slice of statements and rewrites every matching
// call expression in-place (structurally — original nodes are not mutated).
func (r *Registry) ApplyToStmts(stmts []ast.Stmt, renderer ast.Expr) []ast.Stmt {
	out := make([]ast.Stmt, len(stmts))
	for i, s := range stmts {
		out[i] = r.applyToStmt(s, renderer)
	}
	return out
}

func (r *Registry) applyToStmt(stmt ast.Stmt, renderer ast.Expr) ast.Stmt {
	switch s := stmt.(type) {

	case *ast.AssignStmt:
		ns := *s
		ns.Rhs = r.applyToExprs(s.Rhs, renderer)
		return &ns

	case *ast.ExprStmt:
		ns := *s
		ns.X = r.applyToExpr(s.X, renderer)
		return &ns

	case *ast.DeclStmt:
		gd, ok := s.Decl.(*ast.GenDecl)
		if !ok {
			return s
		}
		newSpecs := make([]ast.Spec, len(gd.Specs))
		for i, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				newSpecs[i] = spec
				continue
			}
			nvs := *vs
			nvs.Values = r.applyToExprs(vs.Values, renderer)
			newSpecs[i] = &nvs
		}
		ngd := *gd
		ngd.Specs = newSpecs
		return &ast.DeclStmt{Decl: &ngd}

	default:
		return stmt
	}
}

func (r *Registry) applyToExprs(exprs []ast.Expr, renderer ast.Expr) []ast.Expr {
	out := make([]ast.Expr, len(exprs))
	for i, e := range exprs {
		out[i] = r.applyToExpr(e, renderer)
	}
	return out
}

func (r *Registry) applyToExpr(expr ast.Expr, renderer ast.Expr) ast.Expr {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return expr
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return expr
	}
	for _, t := range r.PreambleTransforms {
		if t.Match(sel) {
			return t.Apply(call, renderer)
		}
	}
	return expr
}
