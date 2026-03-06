package compiler

import "go/ast"

// defaultTransforms is the list of built-in preamble rewrites.
// To add a new one, append a PreambleTransform to this slice.
// The Match and Apply functions receive real go/ast nodes.
var defaultTransforms = []PreambleTransform{
	{
		// gene.Value(x) → signal.Value(x, renderer.Update)
		Name:  "gene.Value",
		Match: matchPkg("gene", "Value"),
		Apply: injectRendererUpdate,
	},
	{
		// signal.Value(x) → signal.Value(x, renderer.Update)
		Name:  "signal.Value",
		Match: matchPkg("signal", "Value"),
		Apply: injectRendererUpdate,
	},
	{
		// gene.Effect(fn) → gene.UseEffect(fn)
		Name:  "gene.Effect",
		Match: matchPkg("gene", "Effect"),
		Apply: renameMethod("gene", "UseEffect"),
	},
}

// ── helpers for building transforms ──────────────────────────────────────
//
// matchPkg and the Apply builders below are the only things you need to
// write when adding a new transform. No parser or codegen changes required.

// matchPkg returns a Match function that recognises pkg.method calls.
func matchPkg(pkg, method string) func(*ast.SelectorExpr) bool {
	return func(sel *ast.SelectorExpr) bool {
		ident, ok := sel.X.(*ast.Ident)
		return ok && ident.Name == pkg && sel.Sel.Name == method
	}
}

// injectRendererUpdate appends renderer.Update as the last argument.
func injectRendererUpdate(call *ast.CallExpr, renderer ast.Expr) *ast.CallExpr {
	newArgs := make([]ast.Expr, len(call.Args)+1)
	copy(newArgs, call.Args)
	newArgs[len(call.Args)] = &ast.SelectorExpr{
		X:   renderer,
		Sel: ast.NewIdent("Update"),
	}
	return &ast.CallExpr{Fun: call.Fun, Args: newArgs}
}

// renameMethod returns an Apply that renames the method call to pkg.newMethod,
// leaving all arguments unchanged.
func renameMethod(pkg, newMethod string) func(*ast.CallExpr, ast.Expr) *ast.CallExpr {
	return func(call *ast.CallExpr, _ ast.Expr) *ast.CallExpr {
		return &ast.CallExpr{
			Fun: &ast.SelectorExpr{
				X:   ast.NewIdent(pkg),
				Sel: ast.NewIdent(newMethod),
			},
			Args: call.Args,
		}
	}
}
