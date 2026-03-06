package compiler

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"

	"golang.org/x/net/html"
)

// Parse turns .gene source into a *File AST.
//
// Flow:
//  1. Scan source. On '<[A-Z]' slice out the Gene, parse it with net/html
//     immediately, store the *GeneElement, write a placeholder ident.
//  2. Feed the now-valid Go source to go/parser — imports, types, func
//     signatures, and preamble statements all come from the real Go AST.
//  3. For each gene func, swap the placeholder ident for the *GeneElement
//     we already built, and parse the preamble statements with go/parser.
func Parse(src string) (*File, error) {
	sanitised, geneByPlaceholder, err := scanAndParseGene(src)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	goFile, err := parser.ParseFile(fset, "", sanitised, parser.AllErrors)
	if err != nil {
		return nil, fmt.Errorf("go/parser: %w", err)
	}

	file := &File{Package: goFile.Name.Name}
	for _, imp := range goFile.Imports {
		file.Imports = append(file.Imports, imp.Path.Value)
	}

	for _, decl := range goFile.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			// Import declarations are already captured in file.Imports.
			// Adding them to file.Decls too would cause duplicate import blocks.
			if d.Tok == token.IMPORT {
				continue
			}
			file.Decls = append(file.Decls, &GoDecl{
				Src: srcSlice(sanitised, fset, d.Pos(), d.End()),
			})
		case *ast.FuncDecl:
			gd, err := buildGeneFunc(d, fset, sanitised, geneByPlaceholder)
			if err != nil {
				return nil, err
			}
			file.Decls = append(file.Decls, gd)
		}
	}

	return file, nil
}

// ── step 1: scan source, parse Gene on encounter ───────────────────────────

const placeholderPrefix = "_gene_"

// scanAndParseGene walks the source once. When it hits <[A-Z] it:
//  1. Slices out the Gene block
//  2. Parses it immediately with net/html → *GeneElement
//  3. Stores the element keyed by a placeholder ident name
//  4. Writes the placeholder ident into the sanitised output
func scanAndParseGene(src string) (sanitised string, gene map[string]*GeneElement, err error) {
	runes := []rune(src)
	gene = map[string]*GeneElement{}
	var out strings.Builder
	counter := 0
	i := 0

	for i < len(runes) {
		// Skip string literals — never match < inside "foo<Bar>".
		if runes[i] == '"' || runes[i] == '`' || runes[i] == '\'' {
			start := i
			i = skipStringLit(runes, i)
			out.WriteString(string(runes[start:i]))
			continue
		}
		// Skip line comments.
		if runes[i] == '/' && i+1 < len(runes) && runes[i+1] == '/' {
			start := i
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			out.WriteString(string(runes[start:i]))
			continue
		}

		// Gene root detected — hand off immediately.
		if runes[i] == '<' && i+1 < len(runes) && isUpper(runes[i+1]) {
			geneSrc, end, sliceErr := sliceGeneBlock(runes, i)
			if sliceErr != nil {
				return "", nil, sliceErr
			}
			el, parseErr := parseGene(geneSrc)
			if parseErr != nil {
				return "", nil, fmt.Errorf("parsing gene at offset %d: %w", i, parseErr)
			}
			name := fmt.Sprintf("%s%d", placeholderPrefix, counter)
			counter++
			gene[name] = el
			out.WriteString(name)
			i = end
			continue
		}

		out.WriteRune(runes[i])
		i++
	}

	return out.String(), gene, nil
}

// sliceGeneBlock finds the end of the Gene element starting at pos ('<')
// by tracking open/close depth for the root tag name only.
func sliceGeneBlock(runes []rune, pos int) (string, int, error) {
	start := pos
	i := pos + 1 // skip '<'

	tagStart := i
	for i < len(runes) && isIdentRune(runes[i]) {
		i++
	}
	tag := string(runes[tagStart:i])
	if tag == "" {
		return "", 0, fmt.Errorf("empty Gene tag at offset %d", pos)
	}

	depth := 1
	for i < len(runes) && depth > 0 {
		switch {
		case runes[i] == '<' && i+1 < len(runes) && runes[i+1] == '/':
			i += 2
			closeStart := i
			for i < len(runes) && isIdentRune(runes[i]) {
				i++
			}
			if string(runes[closeStart:i]) == tag {
				depth--
			}
			for i < len(runes) && runes[i] != '>' {
				i++
			}
			i++ // consume '>'

		case runes[i] == '<' && i+1 < len(runes) && isUpper(runes[i+1]):
			i++
			nestedStart := i
			for i < len(runes) && isIdentRune(runes[i]) {
				i++
			}
			if string(runes[nestedStart:i]) == tag {
				depth++
			}

		default:
			i++
		}
	}

	return string(runes[start:i]), i, nil
}

// ── step 2: build GeneFunc / GoDecl from go/parser output ────────────────

func buildGeneFunc(
	fn *ast.FuncDecl,
	fset *token.FileSet,
	src string,
	geneMap map[string]*GeneElement,
) (Decl, error) {
	if fn.Body == nil {
		return &GoDecl{Src: srcSlice(src, fset, fn.Pos(), fn.End())}, nil
	}

	var preambleStmts []ast.Stmt
	var root *GeneElement

	for _, stmt := range fn.Body.List {
		// The Gene root element may appear as either:
		//   <Div>...</Div>         -> ExprStmt{ X: Ident("_gene_0") }
		//   return <Div>...</Div>  -> ReturnStmt{ Results: [Ident("_gene_0")] }
		// Both are valid Gene syntax; handle them the same way.
		var placeholderIdent *ast.Ident

		switch s := stmt.(type) {
		case *ast.ExprStmt:
			if id, ok := s.X.(*ast.Ident); ok && strings.HasPrefix(id.Name, placeholderPrefix) {
				placeholderIdent = id
			}
		case *ast.ReturnStmt:
			if len(s.Results) == 1 {
				if id, ok := s.Results[0].(*ast.Ident); ok && strings.HasPrefix(id.Name, placeholderPrefix) {
					placeholderIdent = id
				}
			}
		}

		if placeholderIdent != nil {
			root = geneMap[placeholderIdent.Name]
			break
		}

		preambleStmts = append(preambleStmts, stmt)
	}

	if root == nil {
		return &GoDecl{Src: srcSlice(src, fset, fn.Pos(), fn.End())}, nil
	}

	return &GeneFunc{
		Name:     fn.Name.Name,
		Params:   fn.Type.Params,
		Preamble: preambleStmts, // already ast.Stmt — no re-parsing needed
		Root:     root,
	}, nil
}

// ── Gene parsing via net/html ──────────────────────────────────────────────

func parseGene(src string) (*GeneElement, error) {
	doc, err := html.Parse(strings.NewReader("<body>" + src + "</body>"))
	if err != nil {
		return nil, err
	}
	body := findHTMLNode(doc, "body")
	if body == nil || body.FirstChild == nil {
		return nil, fmt.Errorf("empty Gene")
	}
	return convertGeneElement(body.FirstChild, src)
}

func convertGeneElement(n *html.Node, src string) (*GeneElement, error) {
	if n.Type != html.ElementNode {
		return nil, fmt.Errorf("expected element, got node type %v", n.Type)
	}
	el := &GeneElement{Tag: restoreCase(n.Data, src)}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		child, err := convertGeneNode(c, src)
		if err != nil {
			return nil, err
		}
		if child != nil {
			el.Children = append(el.Children, child)
		}
	}
	return el, nil
}

func convertGeneNode(n *html.Node, src string) (GeneNode, error) {
	switch n.Type {
	case html.ElementNode:
		return convertGeneElement(n, src)

	case html.TextNode:
		// Text nodes may contain {expr} and [for …] — split them.
		children, err := splitTextNode(n.Data)
		if err != nil {
			return nil, err
		}
		switch len(children) {
		case 0:
			return nil, nil
		case 1:
			return children[0], nil
		default:
			// Multiple nodes: wrap in a transparent fragment.
			return &GeneElement{Tag: "", Children: children}, nil
		}

	default:
		return nil, nil
	}
}

// splitTextNode splits raw HTML text content into GeneText, GeneInterp, and
// GeneFor nodes. {expr} is parsed with go/parser.ParseExpr. [for …] is parsed
// with go/parser as a range statement.
//
// Whitespace rules:
//   - Nodes that are entirely whitespace are dropped.
//   - Leading/trailing whitespace on the outermost text content is trimmed,
//     UNLESS it sits directly adjacent to a GeneInterp or GeneFor node, in
//     which case a single space is preserved (e.g. "My value is {x}").
func splitTextNode(text string) ([]GeneNode, error) {
	var nodes []GeneNode
	runes := []rune(text)
	i := 0
	var buf strings.Builder

	flushText := func() {
		// Strip structural whitespace (newlines, tabs, indentation).
		// Spaces are handled after all nodes are collected.
		s := strings.Trim(buf.String(), "\n\r\t")
		if s != "" {
			nodes = append(nodes, &GeneText{Content: s})
		}
		buf.Reset()
	}

	for i < len(runes) {
		// {expr} interpolation — parse with go/parser.ParseExpr
		if runes[i] == '{' {
			flushText()
			i++
			depth := 1
			start := i
			for i < len(runes) && depth > 0 {
				switch runes[i] {
				case '{':
					depth++
				case '}':
					depth--
				}
				if depth > 0 {
					i++
				}
			}
			exprSrc := strings.TrimSpace(string(runes[start:i]))
			i++ // consume '}'

			expr, err := parser.ParseExpr(exprSrc)
			if err != nil {
				return nil, fmt.Errorf("parsing interpolation {%s}: %w", exprSrc, err)
			}
			nodes = append(nodes, &GeneInterp{Expr: expr})
			continue
		}

		// [for …] block — parse clause and body with go/parser
		if runes[i] == '[' && matchWord(runes, i+1, "for") {
			flushText()
			forNode, end, err := parseForBlock(runes, i)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, forNode)
			i = end
			continue
		}

		buf.WriteRune(runes[i])
		i++
	}

	flushText()
	return trimTextNodes(nodes), nil
}

// trimTextNodes applies the outer-whitespace rules to a flat node list:
//   - A GeneText that is entirely spaces/tabs is dropped unless it sits
//     between two non-text nodes (interp or for), in which case it becomes
//     a single space.
//   - The very first and very last GeneText nodes have their outer spaces
//     stripped unless they are adjacent to a GeneInterp/GeneFor, in which
//     case one space is preserved on the adjacent side.
func trimTextNodes(nodes []GeneNode) []GeneNode {
	var out []GeneNode
	for idx, n := range nodes {
		t, ok := n.(*GeneText)
		if !ok {
			out = append(out, n)
			continue
		}

		content := t.Content

		// Determine what neighbours this text node has.
		prevIsExpr := idx > 0 && isExprNode(nodes[idx-1])
		nextIsExpr := idx < len(nodes)-1 && isExprNode(nodes[idx+1])

		// If the whole thing is whitespace, keep a single space only when
		// it bridges two expression nodes.
		if strings.TrimSpace(content) == "" {
			if prevIsExpr && nextIsExpr {
				out = append(out, &GeneText{Content: " "})
			}
			continue
		}

		// Trim leading spaces unless previous node is an expression.
		if !prevIsExpr {
			content = strings.TrimLeft(content, " 	")
		} else {
			// Collapse any run of leading spaces to a single space.
			trimmed := strings.TrimLeft(content, " 	")
			if len(trimmed) < len(content) {
				content = " " + trimmed
			}
		}

		// Trim trailing spaces unless next node is an expression.
		if !nextIsExpr {
			content = strings.TrimRight(content, " 	")
		} else {
			// Collapse any run of trailing spaces to a single space.
			trimmed := strings.TrimRight(content, " 	")
			if len(trimmed) < len(content) {
				content = trimmed + " "
			}
		}

		if content != "" {
			out = append(out, &GeneText{Content: content})
		}
	}
	return out
}

func isExprNode(n GeneNode) bool {
	switch n.(type) {
	case *GeneInterp, *GeneFor:
		return true
	}
	return false
}

// parseForBlock parses [for clause { stmts; return <El/> }] starting at '['.
// The clause is parsed via go/parser as a range statement.
// The body statements before the return are parsed via go/parser.
func parseForBlock(runes []rune, pos int) (*GeneFor, int, error) {
	i := pos + 1 // skip '['
	for i < len(runes) && runes[i] == ' ' {
		i++
	}
	i += len([]rune("for")) // skip 'for'
	for i < len(runes) && runes[i] == ' ' {
		i++
	}

	// Collect the range clause (everything up to '{').
	clauseStart := i
	for i < len(runes) && runes[i] != '{' {
		i++
	}
	clauseSrc := strings.TrimSpace(string(runes[clauseStart:i]))
	i++ // consume '{'

	// Parse the clause using go/parser by wrapping it as a for statement.
	rangeStmt, err := parseRangeClause(clauseSrc)
	if err != nil {
		return nil, 0, fmt.Errorf("parsing for clause %q: %w", clauseSrc, err)
	}

	// Collect body statements and the return Gene.
	var stmtLines []string
	var retEl *GeneElement

	for i < len(runes) {
		for i < len(runes) && isSpace(runes[i]) {
			i++
		}
		if i >= len(runes) {
			break
		}
		if runes[i] == '}' {
			i++
			break
		}

		// return <Element>
		if matchWord(runes, i, "return") {
			i += len([]rune("return"))
			for i < len(runes) && runes[i] == ' ' {
				i++
			}
			if i < len(runes) && runes[i] == '<' && i+1 < len(runes) && isUpper(runes[i+1]) {
				geneSrc, end, sliceErr := sliceGeneBlock(runes, i)
				if sliceErr != nil {
					return nil, 0, sliceErr
				}
				retEl, err = parseGene(geneSrc)
				if err != nil {
					return nil, 0, err
				}
				i = end
				for i < len(runes) && isSpace(runes[i]) {
					i++
				}
				if i < len(runes) && runes[i] == '}' {
					i++
				}
				break
			}
			// Non-Gene return — treat as a regular statement.
			stmtStart := i - len([]rune("return"))
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			stmtLines = append(stmtLines, strings.TrimSpace(string(runes[stmtStart:i])))
			continue
		}

		// Ordinary statement — collect until end of logical line.
		stmtLines = append(stmtLines, collectStatement(runes, &i))
	}

	// Skip optional ']'.
	for i < len(runes) && isSpace(runes[i]) {
		i++
	}
	if i < len(runes) && runes[i] == ']' {
		i++
	}

	// Parse the collected body statements with go/parser.
	var bodyStmts []ast.Stmt
	if len(stmtLines) > 0 {
		bodyStmts, err = parseStmts(strings.Join(stmtLines, "\n"))
		if err != nil {
			return nil, 0, fmt.Errorf("parsing for body: %w", err)
		}
	}

	return &GeneFor{Range: rangeStmt, Stmts: bodyStmts, Return: retEl}, i, nil
}

// parseRangeClause wraps the clause in a complete Go file and extracts the
// *ast.RangeStmt, giving us Key, Value, Tok, and X for free.
func parseRangeClause(clause string) (*ast.RangeStmt, error) {
	src := fmt.Sprintf("package p; func _(){for %s {}}", clause)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	fn := f.Decls[0].(*ast.FuncDecl)
	rs, ok := fn.Body.List[0].(*ast.RangeStmt)
	if !ok {
		return nil, fmt.Errorf("expected range statement, got %T", fn.Body.List[0])
	}
	rs.Body = nil // we replace the body during codegen
	return rs, nil
}

// parseStmts wraps statements in a complete Go file and extracts them as
// []ast.Stmt, giving us fully-parsed nodes rather than raw strings.
func parseStmts(stmtSrc string) ([]ast.Stmt, error) {
	src := fmt.Sprintf("package p; func _(){\n%s\n}", stmtSrc)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	fn := f.Decls[0].(*ast.FuncDecl)
	return fn.Body.List, nil
}

// collectStatement reads one logical Go statement, handling braced blocks.
func collectStatement(runes []rune, i *int) string {
	start := *i
	depth := 0
	for *i < len(runes) {
		ch := runes[*i]
		switch {
		case ch == '"' || ch == '`' || ch == '\'':
			*i = skipStringLit(runes, *i)
			continue
		case ch == '{' || ch == '(':
			depth++
		case ch == '}' || ch == ')':
			if depth == 0 {
				goto done
			}
			depth--
			if depth == 0 && ch == '}' {
				*i++
				goto done
			}
		case ch == '\n' && depth == 0:
			*i++
			goto done
		}
		*i++
	}
done:
	return strings.TrimSpace(string(runes[start:*i]))
}

// ── helpers ───────────────────────────────────────────────────────────────

func srcSlice(src string, fset *token.FileSet, start, end token.Pos) string {
	s := fset.Position(start).Offset
	e := fset.Position(end).Offset
	if s < 0 || e > len(src) || s > e {
		return ""
	}
	return src[s:e]
}

// restoreCase finds the original-cased tag in src by searching for the
// lowercase version (net/html lowercases all tag names).
func restoreCase(lower, src string) string {
	needle := "<" + lower
	idx := strings.Index(strings.ToLower(src), strings.ToLower(needle))
	if idx < 0 {
		return lower
	}
	return src[idx+1 : idx+len(needle)]
}

func findHTMLNode(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findHTMLNode(c, tag); found != nil {
			return found
		}
	}
	return nil
}

func skipStringLit(runes []rune, i int) int {
	q := runes[i]
	if q == '`' {
		i++
		for i < len(runes) && runes[i] != '`' {
			i++
		}
		return i + 1
	}
	i++
	for i < len(runes) {
		if runes[i] == '\\' {
			i += 2
			continue
		}
		if runes[i] == q {
			return i + 1
		}
		i++
	}
	return i
}

func isUpper(r rune) bool { return r >= 'A' && r <= 'Z' }
func isSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }
func isIdentRune(r rune) bool {
	return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func matchWord(runes []rune, pos int, word string) bool {
	wr := []rune(word)
	if pos+len(wr) > len(runes) {
		return false
	}
	for j, r := range wr {
		if runes[pos+j] != r {
			return false
		}
	}
	after := pos + len(wr)
	return after >= len(runes) || !isIdentRune(runes[after])
}
