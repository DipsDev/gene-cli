package compiler

import "go/ast"

// File is the root of a parsed .gene source file.
type File struct {
	Package string
	Imports []string // import path values, e.g. `"fmt"`
	Decls   []Decl
}

// Decl is a top-level declaration.
type Decl interface{ declNode() }

// GoDecl is any top-level Go declaration passed through unchanged.
type GoDecl struct {
	Src string // original source slice
}

func (g *GoDecl) declNode() {}

// GeneFunc is a function whose body contains a Gene root element.
type GeneFunc struct {
	Name     string
	Params   *ast.FieldList // parsed by go/parser — no manual scanning
	Preamble []ast.Stmt     // parsed Go statements before the Gene root
	Root     *GeneElement
}

func (g *GeneFunc) declNode() {}

// ── Gene nodes ─────────────────────────────────────────────────────────────

type GeneNode interface{ geneNode() }

// GeneElement is <Tag>children</Tag> or <Tag/>.
// Tag == "" is a transparent fragment (inlines its children).
type GeneElement struct {
	Tag      string
	Children []GeneNode
}

func (j *GeneElement) geneNode() {}

// GeneText is a literal text node.
type GeneText struct {
	Content string
}

func (j *GeneText) geneNode() {}

// GeneInterp is {expr} — the expression is fully parsed by go/parser,
// not stored as a raw string.
type GeneInterp struct {
	Expr ast.Expr
}

func (j *GeneInterp) geneNode() {}

// GeneFor is [for clause { stmts; return <El/> }].
//
// Range holds the parsed for/range clause — Key, Value, Tok, and X are set
// but Body is nil (we replace it during codegen).
// Stmts are the parsed loop body statements before the return.
type GeneFor struct {
	Range  *ast.RangeStmt // parsed range clause; Body is always nil here
	Stmts  []ast.Stmt     // parsed pre-return statements
	Return *GeneElement
}

func (j *GeneFor) geneNode() {}
