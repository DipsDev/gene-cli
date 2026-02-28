package compiler

import (
	"fmt"
	"strings"
	"unicode"
)

// Parser converts Gene source text into a *File AST.
type Parser struct {
	src []rune
	pos int
}

func NewParser(src string) *Parser {
	return &Parser{src: []rune(src)}
}

// ── top-level ──────────────────────────────────────────────────────────────

func (p *Parser) ParseFile() (*File, error) {
	file := &File{}

	for !p.atEnd() {
		p.skipWS()
		if p.atEnd() {
			break
		}

		// package declaration
		if p.matchWord("package") {
			line := p.readLine()
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				file.Package = parts[1]
			}
			continue
		}

		// import declaration
		if p.matchWord("import") {
			imports, err := p.parseImports()
			if err != nil {
				return nil, err
			}
			file.Imports = append(file.Imports, imports...)
			continue
		}

		// function declaration
		if p.matchWord("func") {
			decl, err := p.parseFuncDecl()
			if err != nil {
				return nil, err
			}
			file.Decls = append(file.Decls, decl)
			continue
		}

		// type / var / const – consume the keyword first, then collect the
		// rest of the declaration via parseGoDecl so we always advance.
		if p.matchWord("type") || p.matchWord("var") || p.matchWord("const") {
			keyword := p.readIdent() // consume the keyword word
			rest, err := p.parseGoDecl()
			if err != nil {
				return nil, err
			}
			// Reconstruct the full declaration text.
			rest.Code = keyword + rest.Code
			file.Decls = append(file.Decls, rest)
			continue
		}

		// anything else – pass through. parseGoDecl is only reached here
		// when the cursor is NOT sitting on a known keyword, so it will
		// always advance at least one character.
		decl, err := p.parseGoDecl()
		if err != nil {
			return nil, err
		}
		file.Decls = append(file.Decls, decl)
	}

	return file, nil
}

// ── import parsing ─────────────────────────────────────────────────────────

func (p *Parser) parseImports() ([]string, error) {
	p.skipHWS() // horizontal whitespace

	if p.peek() == '(' {
		// grouped: import ( "a" "b" )
		p.advance() // consume (
		var paths []string
		for !p.atEnd() {
			p.skipWS()
			if p.peek() == ')' {
				p.advance()
				break
			}
			line := strings.TrimSpace(p.readLine())
			if line != "" {
				paths = append(paths, line)
			}
		}
		return paths, nil
	}

	// single: import "path"
	line := strings.TrimSpace(p.readLine())
	return []string{line}, nil
}

// ── declaration parsing ────────────────────────────────────────────────────

// parseGoDecl collects a generic Go top-level declaration until the next blank
// line at depth 0 or the end of a braced block at depth 0.
func (p *Parser) parseGoDecl() (*GoDecl, error) {
	start := p.pos
	depth := 0

	for !p.atEnd() {
		ch := p.peek()

		if ch == '"' || ch == '`' || ch == '\'' {
			p.skipStringLit(ch)
			continue
		}
		if ch == '/' && p.peekAt(1) == '/' {
			p.skipLineComment()
			continue
		}
		if ch == '/' && p.peekAt(1) == '*' {
			p.skipBlockComment()
			continue
		}

		if ch == '{' || ch == '(' || ch == '[' {
			depth++
			p.advance()
			continue
		}
		if ch == '}' || ch == ')' || ch == ']' {
			depth--
			p.advance()
			if depth < 0 {
				// overshot – put the char back conceptually (just stop)
				break
			}
			if depth == 0 {
				break
			}
			continue
		}

		// stop at a new top-level declaration keyword, but only after we have
		// consumed at least one character (pos > start), so we never return an
		// empty slice and cause the caller to spin forever.
		if p.pos > start && depth == 0 && (p.matchWord("func") || p.matchWord("type") ||
			p.matchWord("var") || p.matchWord("const") || p.matchWord("import") ||
			p.matchWord("package")) {
			break
		}

		p.advance()
	}

	return &GoDecl{Code: string(p.src[start:p.pos])}, nil
}

// parseFuncDecl parses a function. It detects whether the body contains JSX
// and returns either a *GeneFunc or *GoDecl.
func (p *Parser) parseFuncDecl() (Decl, error) {
	start := p.pos

	// consume "func"
	p.consumeWord("func")
	p.skipHWS()

	// function name
	name := p.readIdent()
	p.skipHWS()

	// params (balanced parens)
	if p.peek() != '(' {
		return nil, fmt.Errorf("expected '(' after func name %q", name)
	}
	rawParams, err := p.readBalanced('(', ')')
	if err != nil {
		return nil, err
	}
	params := strings.TrimSpace(rawParams[1 : len(rawParams)-1]) // strip outer ()

	p.skipHWS()

	// If there's a return type before '{', this is a regular Go func → pass through
	if p.peek() != '{' {
		// consume the return type and body as raw text
		_ = p.readUntilChar('{')
		body, err := p.readBalanced('{', '}')
		if err != nil {
			return nil, err
		}
		_ = body
		return &GoDecl{Code: string(p.src[start:p.pos])}, nil
	}

	// parse the body; detect JSX
	preamble, root, err := p.parseFuncBody()
	if err != nil {
		return nil, err
	}

	if root == nil {
		// no JSX → regular Go function, emit as-is
		return &GoDecl{Code: string(p.src[start:p.pos])}, nil
	}

	return &GeneFunc{
		Name:     name,
		Params:   params,
		Preamble: preamble,
		Root:     root,
	}, nil
}

// parseFuncBody parses the body of a Gene function (starting at '{').
// It accumulates preamble Go statements until it hits a JSX root element.
// Returns (preamble, root JSX element or nil if none, error).
func (p *Parser) parseFuncBody() (string, *JSXElement, error) {
	if p.peek() != '{' {
		return "", nil, fmt.Errorf("expected '{' at start of function body")
	}
	p.advance() // consume {

	depth := 1
	preambleStart := p.pos

	for !p.atEnd() && depth > 0 {
		ch := p.peek()

		// skip string/comment to avoid false positives
		if ch == '"' || ch == '`' || ch == '\'' {
			p.skipStringLit(ch)
			continue
		}
		if ch == '/' && p.peekAt(1) == '/' {
			p.skipLineComment()
			continue
		}
		if ch == '/' && p.peekAt(1) == '*' {
			p.skipBlockComment()
			continue
		}

		if ch == '{' || ch == '(' || ch == '[' {
			depth++
			p.advance()
			continue
		}

		if ch == '}' || ch == ')' || ch == ']' {
			depth--
			if depth == 0 {
				p.advance() // consume closing }
				// no JSX found
				return "", nil, nil
			}
			p.advance()
			continue
		}

		// JSX root: '<' followed by uppercase letter at depth==1 (statement level)
		if ch == '<' && depth == 1 && isUpperASCII(p.peekAt(1)) {
			preamble := string(p.src[preambleStart:p.pos])

			// parse the root JSX element
			root, err := p.parseJSXElement()
			if err != nil {
				return "", nil, err
			}

			// skip to closing } of the function
			for !p.atEnd() {
				c := p.peek()
				if c == '}' {
					depth--
					p.advance()
					if depth == 0 {
						break
					}
				} else {
					p.advance()
				}
			}

			return preamble, root, nil
		}

		p.advance()
	}

	return "", nil, nil
}

// ── JSX parsing ────────────────────────────────────────────────────────────

// parseJSXElement parses <Tag ...>children</Tag> or <Tag/>.
func (p *Parser) parseJSXElement() (*JSXElement, error) {
	if p.peek() != '<' {
		return nil, fmt.Errorf("expected '<', got %q", p.peek())
	}
	p.advance() // consume <

	tag := p.readIdent()
	if tag == "" {
		return nil, fmt.Errorf("expected JSX tag name")
	}

	p.skipHWS()

	// self-closing: />
	if p.peek() == '/' && p.peekAt(1) == '>' {
		p.advance()
		p.advance()
		return &JSXElement{Tag: tag}, nil
	}

	// closing >
	if p.peek() != '>' {
		return nil, fmt.Errorf("expected '>' after <%s, got %q", tag, p.peek())
	}
	p.advance()

	children, err := p.parseJSXChildren(tag)
	if err != nil {
		return nil, err
	}

	return &JSXElement{Tag: tag, Children: children}, nil
}

// parseJSXChildren parses child nodes until </tag> is found.
func (p *Parser) parseJSXChildren(parentTag string) ([]JSXNode, error) {
	var children []JSXNode

	for !p.atEnd() {
		// skip whitespace-only lines between children
		p.skipJSXWhitespace()

		if p.atEnd() {
			return nil, fmt.Errorf("unexpected EOF inside <%s>", parentTag)
		}

		// close tag </Tag>
		if p.peek() == '<' && p.peekAt(1) == '/' {
			p.advance() // <
			p.advance() // /
			closeTag := p.readIdent()
			p.skipHWS()
			if p.peek() == '>' {
				p.advance()
			}
			if closeTag != parentTag {
				return nil, fmt.Errorf("mismatched tags: </%s> closes <%s>", closeTag, parentTag)
			}
			break
		}

		// nested element <Tag>
		if p.peek() == '<' && isUpperASCII(p.peekAt(1)) {
			child, err := p.parseJSXElement()
			if err != nil {
				return nil, err
			}
			children = append(children, child)
			continue
		}

		// JSX expression {expr}
		if p.peek() == '{' {
			interp, err := p.parseJSXInterp()
			if err != nil {
				return nil, err
			}
			children = append(children, interp)
			continue
		}

		// JSX for block [for ...]
		if p.peek() == '[' {
			forNode, err := p.parseJSXFor()
			if err != nil {
				return nil, err
			}
			children = append(children, forNode)
			continue
		}

		// text node
		text := p.readJSXText()
		if strings.Trim(text, "\n\r\t") != "" {
			children = append(children, &JSXText{Content: strings.TrimSpace(text)})
		} else if !p.atEnd() {
			// readJSXText returned empty because it immediately hit a '<', '{', or
			// '[' that none of the branches above consumed. This means it's a
			// character we don't recognise as valid JSX (e.g. a stray '<' before
			// a lowercase tag). Advance one rune to guarantee progress and avoid
			// an infinite loop.
			p.advance()
		}
	}

	return children, nil
}

// parseJSXInterp parses {goExpr}.
func (p *Parser) parseJSXInterp() (*JSXInterp, error) {
	p.advance() // consume {
	depth := 1
	start := p.pos

	for !p.atEnd() && depth > 0 {
		ch := p.peek()
		if ch == '"' || ch == '`' || ch == '\'' {
			p.skipStringLit(ch)
			continue
		}
		if ch == '{' {
			depth++
		} else if ch == '}' {
			depth--
			if depth == 0 {
				break
			}
		}
		p.advance()
	}

	expr := strings.TrimSpace(string(p.src[start:p.pos]))
	p.advance() // consume }
	return &JSXInterp{Expr: expr}, nil
}

// parseJSXFor parses:
//
//	[for clause {
//	    ...stmts...
//	    return <Element/>
//	}]
func (p *Parser) parseJSXFor() (*JSXFor, error) {
	p.advance() // consume [
	p.skipWS()

	if !p.matchWord("for") {
		return nil, fmt.Errorf("expected 'for' inside JSX [...]")
	}
	p.consumeWord("for")
	p.skipHWS()

	// read clause up to '{'
	clause := strings.TrimSpace(p.readUntilChar('{'))
	p.advance() // consume {

	var stmts []string
	var retEl *JSXElement

	for !p.atEnd() {
		p.skipWS()

		// end of for block
		if p.peek() == '}' {
			p.advance()
			break
		}

		// return <Element>
		if p.matchWord("return") {
			p.consumeWord("return")
			p.skipHWS()
			if p.peek() == '<' && isUpperASCII(p.peekAt(1)) {
				el, err := p.parseJSXElement()
				if err != nil {
					return nil, err
				}
				retEl = el
				p.skipWS()
				// expect } to close the for block
				if p.peek() == '}' {
					p.advance()
				}
				break
			}
			// return with non-JSX value
			line := "return " + strings.TrimSpace(p.readLine())
			stmts = append(stmts, line)
			continue
		}

		// ordinary statement – collect up to newline (handles nested braces)
		stmt := p.collectGoStatement()
		if strings.TrimSpace(stmt) != "" {
			stmts = append(stmts, strings.TrimSpace(stmt))
		}
	}

	p.skipWS()
	if p.peek() == ']' {
		p.advance() // consume ]
	}

	return &JSXFor{
		Clause: clause,
		Stmts:  stmts,
		Return: retEl,
	}, nil
}

// collectGoStatement reads one Go statement inside a for body.
// Handles single-line and multi-line (braced) statements.
func (p *Parser) collectGoStatement() string {
	start := p.pos
	depth := 0

	for !p.atEnd() {
		ch := p.peek()

		if ch == '"' || ch == '`' || ch == '\'' {
			p.skipStringLit(ch)
			continue
		}
		if ch == '/' && p.peekAt(1) == '/' {
			p.skipLineComment()
			continue
		}

		if ch == '{' || ch == '(' || ch == '[' {
			depth++
			p.advance()
			continue
		}
		if ch == '}' || ch == ')' || ch == ']' {
			if depth == 0 {
				// belongs to the enclosing for block — stop without consuming
				break
			}
			depth--
			p.advance()
			if depth == 0 && ch == '}' {
				// closing brace of an if/for/switch block — include it and stop
				break
			}
			// closing ) or ] back to depth 0 is fine; keep reading the statement
			continue
		}

		if ch == '\n' && depth == 0 {
			p.advance()
			break
		}

		p.advance()
	}

	return string(p.src[start:p.pos])
}

// ── helpers ────────────────────────────────────────────────────────────────

func (p *Parser) atEnd() bool { return p.pos >= len(p.src) }

func (p *Parser) peek() rune {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *Parser) peekAt(offset int) rune {
	i := p.pos + offset
	if i >= len(p.src) {
		return 0
	}
	return p.src[i]
}

func (p *Parser) advance() rune {
	ch := p.src[p.pos]
	p.pos++
	return ch
}

// matchWord returns true if the next non-whitespace text starts with `word`
// followed by a non-identifier character.
func (p *Parser) matchWord(word string) bool {
	runes := []rune(word)
	for i, r := range runes {
		if p.pos+i >= len(p.src) || p.src[p.pos+i] != r {
			return false
		}
	}
	after := p.pos + len(runes)
	if after < len(p.src) && (isIdentRune(p.src[after])) {
		return false
	}
	return true
}

func (p *Parser) consumeWord(word string) {
	p.pos += len([]rune(word))
}

func (p *Parser) readIdent() string {
	start := p.pos
	for !p.atEnd() && isIdentRune(p.peek()) {
		p.advance()
	}
	return string(p.src[start:p.pos])
}

func (p *Parser) readLine() string {
	start := p.pos
	for !p.atEnd() && p.peek() != '\n' {
		p.advance()
	}
	if !p.atEnd() {
		p.advance() // consume \n
	}
	return string(p.src[start:p.pos])
}

func (p *Parser) readUntilChar(ch rune) string {
	start := p.pos
	for !p.atEnd() && p.peek() != ch {
		p.advance()
	}
	return string(p.src[start:p.pos])
}

// readBalanced reads a balanced delimited region, e.g. '(' … ')' or '{' … '}'.
func (p *Parser) readBalanced(open, close rune) (string, error) {
	if p.peek() != open {
		return "", fmt.Errorf("expected %q, got %q", open, p.peek())
	}
	start := p.pos
	depth := 0

	for !p.atEnd() {
		ch := p.peek()
		if ch == '"' || ch == '`' || ch == '\'' {
			p.skipStringLit(ch)
			continue
		}
		if ch == open {
			depth++
		} else if ch == close {
			depth--
			if depth == 0 {
				p.advance()
				break
			}
		}
		p.advance()
	}

	if depth != 0 {
		return "", fmt.Errorf("unbalanced %q", open)
	}
	return string(p.src[start:p.pos]), nil
}

// readJSXText reads text content in a JSX child context (stops at '<', '{', '[').
func (p *Parser) readJSXText() string {
	start := p.pos
	for !p.atEnd() {
		ch := p.peek()
		if ch == '<' || ch == '{' || ch == '[' {
			break
		}
		p.advance()
	}
	return string(p.src[start:p.pos])
}

// skipWS skips all whitespace including newlines.
func (p *Parser) skipWS() {
	for !p.atEnd() && unicode.IsSpace(p.peek()) {
		p.advance()
	}
}

// skipHWS skips horizontal whitespace (spaces and tabs only).
func (p *Parser) skipHWS() {
	for !p.atEnd() && (p.peek() == ' ' || p.peek() == '\t') {
		p.advance()
	}
}

// skipJSXWhitespace skips whitespace that only contains spaces, tabs, newlines
// (used between JSX children to ignore indentation).
func (p *Parser) skipJSXWhitespace() {
	for !p.atEnd() && (p.peek() == ' ' || p.peek() == '\t' || p.peek() == '\n' || p.peek() == '\r') {
		p.advance()
	}
}

func (p *Parser) skipStringLit(quote rune) {
	if quote == '`' {
		p.advance() // opening `
		for !p.atEnd() && p.peek() != '`' {
			p.advance()
		}
		if !p.atEnd() {
			p.advance() // closing `
		}
		return
	}
	p.advance() // opening quote
	for !p.atEnd() {
		ch := p.advance()
		if ch == '\\' {
			if !p.atEnd() {
				p.advance()
			}
			continue
		}
		if ch == quote {
			break
		}
	}
}

func (p *Parser) skipLineComment() {
	for !p.atEnd() && p.peek() != '\n' {
		p.advance()
	}
}

func (p *Parser) skipBlockComment() {
	p.advance() // /
	p.advance() // *
	for !p.atEnd() {
		if p.peek() == '*' && p.peekAt(1) == '/' {
			p.advance()
			p.advance()
			break
		}
		p.advance()
	}
}

func isIdentRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isUpperASCII(r rune) bool {
	return r >= 'A' && r <= 'Z'
}
