package compiler

// File is the root of a parsed .gene source file.
type File struct {
	Package string   // e.g. "main"
	Imports []string // raw import paths, e.g. `"fmt"`
	Decls   []Decl
}

// Decl is a top-level declaration.
type Decl interface{ declNode() }

// GoDecl is any top-level Go declaration passed through unchanged
// (type, const, var, non-gene func, etc.).
type GoDecl struct {
	Code string
}

func (g *GoDecl) declNode() {}

// GeneFunc is a function whose body contains a top-level JSX element.
// It will be transformed into a proper Go function returning elements.Element.
type GeneFunc struct {
	Name     string // function name
	Params   string // raw params string (without the outer parens)
	Preamble string // raw Go statements before the JSX root
	Root     *JSXElement
}

func (g *GeneFunc) declNode() {}

// ---------- JSX nodes ----------

// JSXNode is implemented by all nodes that can appear in a JSX tree.
type JSXNode interface{ jsxNode() }

// JSXElement is <Tag>children</Tag> or <Tag/>.
type JSXElement struct {
	Tag      string
	Children []JSXNode
}

func (j *JSXElement) jsxNode() {}

// JSXText is a literal text node between tags.
type JSXText struct {
	Content string
}

func (j *JSXText) jsxNode() {}

// JSXInterp is a Go expression interpolated into JSX: {expr}.
type JSXInterp struct {
	Expr string
}

func (j *JSXInterp) jsxNode() {}

// JSXFor is a reactive for-loop inside JSX:
//
//	[for clause {
//	    ...stmts...
//	    return <Element/>
//	}]
type JSXFor struct {
	Clause string   // e.g. "index, option := range options"
	Stmts  []string // body statements before the return
	Return *JSXElement
}

func (j *JSXFor) jsxNode() {}
