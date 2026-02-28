package compiler

import (
	"fmt"
	"strings"
)

// tagConstructors maps JSX tag names to their elements.New* constructors.
var tagConstructors = map[string]string{
	"Div":  "__gene_elements.NewDiv",
	"Text": "__gene_elements.NewText",
	"Span": "__gene_elements.NewSpan",
}

// CodeGen generates Go source from a *File AST.
type CodeGen struct {
	varCounter int
}

func NewCodeGen() *CodeGen { return &CodeGen{} }

func (g *CodeGen) nextVar(prefix string) string {
	g.varCounter++
	return fmt.Sprintf("_%s%d", prefix, g.varCounter)
}

// ── top-level ──────────────────────────────────────────────────────────────

func (g *CodeGen) Generate(file *File) string {
	var sb strings.Builder

	if file.Package != "" {
		sb.WriteString(fmt.Sprintf("package %s\n\n", file.Package))
	}

	imports := g.buildImports(file.Imports, file.Decls)
	if len(imports) > 0 {
		sb.WriteString("import (\n")
		for _, imp := range imports {
			sb.WriteString(fmt.Sprintf("\t%s\n", imp))
		}
		sb.WriteString(")\n\n")
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *GoDecl:
			sb.WriteString(d.Code)
			if !strings.HasSuffix(strings.TrimSpace(d.Code), "\n") {
				sb.WriteString("\n")
			}
			sb.WriteString("\n")
		case *GeneFunc:
			sb.WriteString(g.genGeneFunc(d))
			sb.WriteString("\n")
		}
	}

	return sb.String()
}

func (g *CodeGen) buildImports(userImports []string, decls []Decl) []string {
	seen := map[string]bool{}
	var result []string

	add := func(imp string) {
		if !seen[imp] {
			seen[imp] = true
			result = append(result, imp)
		}
	}

	for _, imp := range userImports {
		add(imp)
	}

	hasGeneFuncs := false
	for _, d := range decls {
		if _, ok := d.(*GeneFunc); ok {
			hasGeneFuncs = true
			break
		}
	}

	if hasGeneFuncs {
		add(`__gene_view "github.com/DipsDev/gene/view"`)
		add(`__gene_elements "github.com/DipsDev/gene/elements"`)
		add(`__gene_signal "github.com/DipsDev/gene/signal"`)
	}

	return result
}

// ── function generation ────────────────────────────────────────────────────

func (g *CodeGen) genGeneFunc(fn *GeneFunc) string {
	var sb strings.Builder

	params := fn.Params
	if params == "" {
		params = "renderer *__gene_view.Renderer"
	} else {
		params = "renderer *__gene_view.Renderer, " + params
	}

	sb.WriteString(fmt.Sprintf("func %s(%s) __gene_elements.Element {\n", fn.Name, params))

	if strings.TrimSpace(fn.Preamble) != "" {
		sb.WriteString(g.transformPreamble(fn.Preamble))
	}

	sb.WriteString("\n\treturn __gene_elements.NewComponent(func() __gene_elements.Element {\n")
	sb.WriteString(g.genElement(fn.Root, "\t\t"))
	sb.WriteString("\t})\n}\n")

	return sb.String()
}

// ── preamble transform table ───────────────────────────────────────────────
//
// Two rewrite kinds:
//
//   rewriteInjectArg  – rename the call and append extra args to the arg list.
//                       e.g. gene.Value(x)  →  signal.Value(x, renderer.Update)
//
//   rewriteRenameOnly – rename the call only, leave arguments untouched.
//                       e.g. gene.Effect(fn)  →  gene.UseEffect(fn)
//
// To add a new rewrite just append a row to preambleRules — nothing else changes.

type rewriteKind int

const (
	rewriteInjectArg rewriteKind = iota
	rewriteRenameOnly
)

type preambleRule struct {
	from  string // source pattern including opening '('
	to    string // replacement including opening '('
	extra string // extra args to append (rewriteInjectArg only)
	kind  rewriteKind
}

var preambleRules = []preambleRule{
	// gene.Value(x)   →  signal.Value(x, renderer.Update)
	{from: "gene.Value(", to: "__gene_signal.Value(", extra: ", renderer.Update", kind: rewriteInjectArg},
	// gene.Effect(fn) →  gene.UseEffect(fn)
	{from: "gene.Use(", to: "__gene_signal.Use(", kind: rewriteRenameOnly},
	{from: "gene.Interval(", to: "__gene_signal.UseInterval(", kind: rewriteRenameOnly},
	{from: "gene.Timeout(", to: "__gene_signal.Timeout(", kind: rewriteRenameOnly},
}

func (g *CodeGen) transformPreamble(code string) string {
	return applyPreambleRules(code, preambleRules)
}

// applyPreambleRules scans src left-to-right; first matching rule at each
// position wins.
func applyPreambleRules(src string, rules []preambleRule) string {
	var sb strings.Builder
	runes := []rune(src)
	i := 0

	for i < len(runes) {
		matched := false
		for _, rule := range rules {
			needle := []rune(rule.from)
			if !matchRuneSlice(runes, i, needle) {
				continue
			}
			matched = true
			i += len(needle)

			// Collect balanced argument list.
			depth := 1
			argStart := i
			for i < len(runes) && depth > 0 {
				ch := runes[i]
				if ch == '(' {
					depth++
				} else if ch == ')' {
					depth--
					if depth == 0 {
						break
					}
				}
				i++
			}
			args := string(runes[argStart:i])
			i++ // consume closing ')'

			sb.WriteString(rule.to)
			sb.WriteString(args)
			if rule.kind == rewriteInjectArg {
				sb.WriteString(rule.extra)
			}
			sb.WriteRune(')')
			break
		}

		if !matched {
			sb.WriteRune(runes[i])
			i++
		}
	}

	return sb.String()
}

func matchRuneSlice(src []rune, pos int, needle []rune) bool {
	if pos+len(needle) > len(src) {
		return false
	}
	for i, r := range needle {
		if src[pos+i] != r {
			return false
		}
	}
	return true
}

// ── JSX element generation ─────────────────────────────────────────────────

func (g *CodeGen) genElement(el *JSXElement, indent string) string {
	if el.Tag == "Text" {
		return g.genTextElement(el, indent)
	}
	return g.genContainerElement(el, indent)
}

func (g *CodeGen) genElementAsExpr(el *JSXElement, indent string) (setup string, expr string) {
	if el.Tag == "Text" {
		return "", g.textElementExpr(el)
	}

	varName := g.nextVar("el")
	ctor := tagConstructors[el.Tag]
	if ctor == "" {
		ctor = "__gene_elements.New" + el.Tag
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s%s := %s()\n", indent, varName, ctor))
	for _, child := range el.Children {
		sb.WriteString(g.genChildAppend(child, varName, indent))
	}

	return sb.String(), varName
}

func (g *CodeGen) genContainerElement(el *JSXElement, indent string) string {
	varName := g.nextVar("el")
	ctor := tagConstructors[el.Tag]
	if ctor == "" {
		ctor = "__gene_elements.New" + el.Tag
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s%s := %s()\n", indent, varName, ctor))
	for _, child := range el.Children {
		sb.WriteString(g.genChildAppend(child, varName, indent))
	}
	sb.WriteString(fmt.Sprintf("%sreturn %s\n", indent, varName))
	return sb.String()
}

func (g *CodeGen) genTextElement(el *JSXElement, indent string) string {
	return fmt.Sprintf("%sreturn %s\n", indent, g.textElementExpr(el))
}

func (g *CodeGen) textElementExpr(el *JSXElement) string {
	if len(el.Children) == 0 {
		return `__gene_elements.NewText("")`
	}
	var fmtParts []string
	var args []string
	for _, child := range el.Children {
		switch c := child.(type) {
		case *JSXText:
			fmtParts = append(fmtParts, c.Content)
		case *JSXInterp:
			fmtParts = append(fmtParts, "%v")
			args = append(args, c.Expr)
		}
	}
	if len(args) == 0 {
		return fmt.Sprintf("__gene_elements.NewText(%q)", strings.Join(fmtParts, ""))
	}
	return fmt.Sprintf("__gene_elements.NewText(fmt.Sprintf(%q, %s))",
		strings.Join(fmtParts, ""), strings.Join(args, ", "))
}

func (g *CodeGen) genChildAppend(child JSXNode, parentVar, indent string) string {
	switch c := child.(type) {
	case *JSXElement:
		setup, expr := g.genElementAsExpr(c, indent)
		return setup + fmt.Sprintf("%s%s.AppendChild(%s)\n", indent, parentVar, expr)
	case *JSXInterp:
		return fmt.Sprintf("%s%s.AppendChild(__gene_elements.NewText(fmt.Sprintf(\"%%v\", %s)))\n",
			indent, parentVar, c.Expr)
	case *JSXText:
		text := strings.TrimSpace(c.Content)
		if text == "" {
			return ""
		}
		return fmt.Sprintf("%s%s.AppendChild(__gene_elements.NewText(%q))\n", indent, parentVar, text)
	case *JSXFor:
		return g.genJSXFor(c, parentVar, indent)
	default:
		return ""
	}
}

func (g *CodeGen) genJSXFor(f *JSXFor, parentVar, indent string) string {
	var sb strings.Builder
	inner := indent + "\t"

	sb.WriteString(fmt.Sprintf("%sfor %s {\n", indent, f.Clause))
	for _, stmt := range f.Stmts {
		sb.WriteString(fmt.Sprintf("%s%s\n", inner, stmt))
	}
	if f.Return != nil {
		setup, expr := g.genElementAsExpr(f.Return, inner)
		if setup != "" {
			sb.WriteString(setup)
		}
		sb.WriteString(fmt.Sprintf("%s%s.AppendChild(%s)\n", inner, parentVar, expr))
	}
	sb.WriteString(fmt.Sprintf("%s}\n", indent))
	return sb.String()
}
