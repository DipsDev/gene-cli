package compiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"strings"
)

// CodeGen generates Go source from a *File AST.
// It builds go/ast nodes directly and prints them with go/printer.
// No fmt.Sprintf template strings are used for emitting code.
type CodeGen struct {
	reg     *Registry
	counter int
	fset    *token.FileSet
}

func NewCodeGen(reg *Registry) *CodeGen {
	return &CodeGen{
		reg:  reg,
		fset: token.NewFileSet(),
	}
}

func (g *CodeGen) nextVar(prefix string) string {
	g.counter++
	return fmt.Sprintf("_%s%d", prefix, g.counter)
}

// ── top level ─────────────────────────────────────────────────────────────

func (g *CodeGen) Generate(file *File) (string, error) {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("package %s\n\n", file.Package))

	imports := g.buildImports(file)
	if len(imports) > 0 {
		impDecl := &ast.GenDecl{
			Tok: token.IMPORT,
		}
		for _, path := range imports {
			impDecl.Specs = append(impDecl.Specs, &ast.ImportSpec{
				Path: &ast.BasicLit{Kind: token.STRING, Value: path},
			})
		}
		sb.WriteString(g.printNode(impDecl))
		sb.WriteString("\n\n")
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *GoDecl:
			sb.WriteString(d.Src)
			sb.WriteString("\n\n")
		case *GeneFunc:
			fn, err := g.buildFuncDecl(d)
			if err != nil {
				return "", fmt.Errorf("generating %s: %w", d.Name, err)
			}
			sb.WriteString(g.printNode(fn))
			sb.WriteString("\n\n")
		}
	}

	return sb.String(), nil
}

func (g *CodeGen) buildImports(file *File) []string {
	seen := map[string]bool{}
	var result []string

	add := func(path string) {
		if !seen[path] {
			seen[path] = true
			result = append(result, path)
		}
	}

	// Always preserve user imports first.
	for _, imp := range file.Imports {
		add(imp)
	}

	hasGeneFuncs := false
	needsFmt := false
	for _, d := range file.Decls {
		fn, ok := d.(*GeneFunc)
		if !ok {
			continue
		}
		hasGeneFuncs = true
		if elementTreeNeedsFmt(fn.Root) {
			needsFmt = true
		}
	}

	if needsFmt {
		add(`"fmt"`)
	}
	if hasGeneFuncs {
		add(`"github.com/yourname/gene"`)
		add(`"github.com/yourname/gene/elements"`)
		add(`"github.com/yourname/gene/signal"`)
	}

	return result
}

// elementTreeNeedsFmt reports whether any Text element in the tree has
// an interpolation — those generate fmt.Sprintf calls.
func elementTreeNeedsFmt(el *GeneElement) bool {
	if el == nil {
		return false
	}
	if el.Tag == "Text" {
		for _, c := range el.Children {
			if _, ok := c.(*GeneInterp); ok {
				return true
			}
		}
	}
	for _, c := range el.Children {
		switch ch := c.(type) {
		case *GeneElement:
			if elementTreeNeedsFmt(ch) {
				return true
			}
		case *GeneFor:
			if elementTreeNeedsFmt(ch.Return) {
				return true
			}
		}
	}
	return false
}

// ── function declaration ──────────────────────────────────────────────────

func (g *CodeGen) buildFuncDecl(fn *GeneFunc) (*ast.FuncDecl, error) {
	// Prepend 'renderer *gene.Renderer' to the parameter list.
	rendererField := &ast.Field{
		Names: []*ast.Ident{ast.NewIdent("renderer")},
		Type:  starExpr(sel("gene", "Renderer")),
	}
	var paramFields []*ast.Field
	paramFields = append(paramFields, rendererField)
	if fn.Params != nil {
		paramFields = append(paramFields, fn.Params.List...)
	}

	// Apply preamble transforms — operates on go/ast nodes, no string scanning.
	renderer := ast.NewIdent("renderer")
	preamble := g.reg.ApplyToStmts(fn.Preamble, renderer)

	// Build the closure body: element setup stmts + return.
	closureStmts, err := g.genElement(fn.Root)
	if err != nil {
		return nil, err
	}

	// func() elements.Element { <closureStmts> }
	closure := &ast.FuncLit{
		Type: &ast.FuncType{
			Results: &ast.FieldList{
				List: []*ast.Field{{Type: sel("elements", "Element")}},
			},
		},
		Body: &ast.BlockStmt{List: closureStmts},
	}

	// return elements.NewComponent(closure)
	returnStmt := &ast.ReturnStmt{
		Results: []ast.Expr{
			call(sel("elements", "NewComponent"), closure),
		},
	}

	var bodyStmts []ast.Stmt
	bodyStmts = append(bodyStmts, preamble...)
	bodyStmts = append(bodyStmts, returnStmt)

	return &ast.FuncDecl{
		Name: ast.NewIdent(fn.Name),
		Type: &ast.FuncType{
			Params: &ast.FieldList{List: paramFields},
			Results: &ast.FieldList{
				List: []*ast.Field{{Type: sel("elements", "Element")}},
			},
		},
		Body: &ast.BlockStmt{List: bodyStmts},
	}, nil
}

// ── element generation ────────────────────────────────────────────────────
//
// Each genX function returns []ast.Stmt to be inserted into the enclosing
// block, plus an ast.Expr that refers to the constructed element.
// No string interpolation — every node is a proper go/ast construct.

// genElement dispatches to the right generator based on tag.
// Returns the statements that set up the element and an expr for it.
func (g *CodeGen) genElement(el *GeneElement) ([]ast.Stmt, error) {
	if el.Tag == "Text" {
		expr, err := g.textExpr(el)
		if err != nil {
			return nil, err
		}
		return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{expr}}}, nil
	}
	return g.containerStmts(el)
}

// containerStmts generates the setup + AppendChild calls for a container
// element and ends with return <varName>.
func (g *CodeGen) containerStmts(el *GeneElement) ([]ast.Stmt, error) {
	varName := g.nextVar("el")
	varIdent := ast.NewIdent(varName)

	// <varName> := <constructor>()
	ctor := g.constructorFor(el.Tag)
	stmts := []ast.Stmt{
		define(varName, call(ctor)),
	}

	// AppendChild for each child
	for _, child := range el.Children {
		childStmts, err := g.genChildAppend(child, varIdent)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, childStmts...)
	}

	// return <varName>
	stmts = append(stmts, &ast.ReturnStmt{Results: []ast.Expr{varIdent}})
	return stmts, nil
}

// genChildAppend produces the statements needed to append one child to parent.
func (g *CodeGen) genChildAppend(child GeneNode, parent ast.Expr) ([]ast.Stmt, error) {
	switch c := child.(type) {

	case *GeneElement:
		if c.Tag == "" {
			// Transparent fragment — inline its children directly.
			var all []ast.Stmt
			for _, fc := range c.Children {
				stmts, err := g.genChildAppend(fc, parent)
				if err != nil {
					return nil, err
				}
				all = append(all, stmts...)
			}
			return all, nil
		}
		if c.Tag == "Text" {
			expr, err := g.textExpr(c)
			if err != nil {
				return nil, err
			}
			return []ast.Stmt{appendChildStmt(parent, expr)}, nil
		}
		// Container child — generate its stmts, capture the last return expr.
		childVar := g.nextVar("el")
		childIdent := ast.NewIdent(childVar)
		ctor := g.constructorFor(c.Tag)
		stmts := []ast.Stmt{define(childVar, call(ctor))}
		for _, grandchild := range c.Children {
			cs, err := g.genChildAppend(grandchild, childIdent)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, cs...)
		}
		stmts = append(stmts, appendChildStmt(parent, childIdent))
		return stmts, nil

	case *GeneText:
		expr := call(sel("elements", "NewText"), strLit(c.Content))
		return []ast.Stmt{appendChildStmt(parent, expr)}, nil

	case *GeneInterp:
		// AppendChild(elements.NewText(fmt.Sprintf("%v", expr)))
		textExpr := call(
			sel("elements", "NewText"),
			call(sel("fmt", "Sprintf"), strLit("%v"), c.Expr),
		)
		return []ast.Stmt{appendChildStmt(parent, textExpr)}, nil

	case *GeneFor:
		forStmt, err := g.genForNode(c, parent)
		if err != nil {
			return nil, err
		}
		return []ast.Stmt{forStmt}, nil

	default:
		return nil, fmt.Errorf("unknown GeneNode type %T", child)
	}
}

// genForNode builds a for/range statement from a *GeneFor node.
func (g *CodeGen) genForNode(f *GeneFor, parent ast.Expr) (*ast.RangeStmt, error) {
	// Body = pre-return stmts + AppendChild(returnElement)
	var bodyStmts []ast.Stmt
	bodyStmts = append(bodyStmts, f.Stmts...)

	if f.Return != nil {
		appendStmts, err := g.genChildAppend(f.Return, parent)
		if err != nil {
			return nil, err
		}
		bodyStmts = append(bodyStmts, appendStmts...)
	}

	return &ast.RangeStmt{
		Key:   f.Range.Key,
		Value: f.Range.Value,
		Tok:   f.Range.Tok,
		X:     f.Range.X,
		Body:  &ast.BlockStmt{List: bodyStmts},
	}, nil
}

// textExpr builds elements.NewText(...) or elements.NewText(fmt.Sprintf(...))
// depending on whether the <Text> has interpolations.
func (g *CodeGen) textExpr(el *GeneElement) (ast.Expr, error) {
	if len(el.Children) == 0 {
		return call(sel("elements", "NewText"), strLit("")), nil
	}

	// Flatten first: a GeneElement{Tag:""} fragment wraps mixed-content
	// text nodes produced by splitTextNode (e.g. "value: " + {expr}).
	// Unwrap all fragments recursively so we only see GeneText/GeneInterp.
	leaves, err := flattenTextChildren(el.Children)
	if err != nil {
		return nil, err
	}

	// Separate the flat children into format-string parts and Go arg expressions.
	var fmtParts []string
	var args []ast.Expr
	for _, child := range leaves {
		switch c := child.(type) {
		case *GeneText:
			fmtParts = append(fmtParts, c.Content)
		case *GeneInterp:
			fmtParts = append(fmtParts, "%v")
			args = append(args, c.Expr)
		default:
			return nil, fmt.Errorf("unexpected node %T inside <Text>", child)
		}
	}

	format := strings.Join(fmtParts, "")
	newText := sel("elements", "NewText")

	if len(args) == 0 {
		return call(newText, strLit(format)), nil
	}

	sprintfArgs := append([]ast.Expr{strLit(format)}, args...)
	return call(newText, call(sel("fmt", "Sprintf"), sprintfArgs...)), nil
}

// flattenTextChildren recursively unwraps GeneElement fragments (Tag == "")
// into their leaf GeneText / GeneInterp nodes.
// A fragment is only ever produced for mixed-content text nodes, so its
// children are guaranteed to be leaves — we still recurse for safety.
func flattenTextChildren(nodes []GeneNode) ([]GeneNode, error) {
	var out []GeneNode
	for _, n := range nodes {
		el, ok := n.(*GeneElement)
		if ok && el.Tag == "" {
			// Transparent fragment — inline its children.
			children, err := flattenTextChildren(el.Children)
			if err != nil {
				return nil, err
			}
			out = append(out, children...)
			continue
		}
		out = append(out, n)
	}
	return out, nil
}

// constructorFor returns the constructor selector for a tag, using the
// registry if present, otherwise defaulting to elements.New<Tag>.
func (g *CodeGen) constructorFor(tag string) *ast.SelectorExpr {
	if h, ok := g.reg.TagHandlers[tag]; ok {
		return sel(h.Pkg, h.Func)
	}
	return sel("elements", "New"+tag)
}

// ── go/ast builder helpers ────────────────────────────────────────────────
//
// These replace all the fmt.Sprintf("...\n", ...) calls that were in the old
// codegen. Each one returns a concrete go/ast node.

// sel builds pkg.Name as a *ast.SelectorExpr.
func sel(pkg, name string) *ast.SelectorExpr {
	return &ast.SelectorExpr{X: ast.NewIdent(pkg), Sel: ast.NewIdent(name)}
}

// starExpr builds *T.
func starExpr(t ast.Expr) *ast.StarExpr {
	return &ast.StarExpr{X: t}
}

// call builds fn(args...).
func call(fn ast.Expr, args ...ast.Expr) *ast.CallExpr {
	return &ast.CallExpr{Fun: fn, Args: args}
}

// define builds name := rhs.
func define(name string, rhs ast.Expr) *ast.AssignStmt {
	return &ast.AssignStmt{
		Lhs: []ast.Expr{ast.NewIdent(name)},
		Tok: token.DEFINE,
		Rhs: []ast.Expr{rhs},
	}
}

// strLit builds a quoted string literal.
func strLit(s string) *ast.BasicLit {
	return &ast.BasicLit{Kind: token.STRING, Value: fmt.Sprintf("%q", s)}
}

// appendChildStmt builds parent.AppendChild(child) as an *ast.ExprStmt.
func appendChildStmt(parent, child ast.Expr) *ast.ExprStmt {
	return &ast.ExprStmt{X: call(
		&ast.SelectorExpr{X: parent, Sel: ast.NewIdent("AppendChild")},
		child,
	)}
}

// printNode prints any go/ast node using go/printer.
func (g *CodeGen) printNode(node ast.Node) string {
	var buf bytes.Buffer
	printer.Fprint(&buf, g.fset, node)
	return buf.String()
}
