package archtest

import (
	"slices"
	"strings"
)

// This file reads SQL just well enough for the check: it splits text into
// tokens, recognises the statements of a migration that create, drop and
// rename tables and foreign keys, and finds the tables a query names after
// FROM, JOIN, INTO and UPDATE. It is deliberately not a parser of SQL: what
// it does not recognise in a migration it reports as "cannot tell", and
// what it does not recognise in a query it ignores.

type tokenKind int

const (
	tokIdent  tokenKind = iota // a word: a keyword or an unquoted name, lower-cased
	tokQuoted                  // a "quoted" name, as written
	tokString                  // a 'string' constant; its text is dropped
	tokDollar                  // a $tag$ … $tag$ string; text is its body
	tokParam                   // $1
	tokNumber                  // 42
	tokPunct                   // ( ) , ; .
	tokOther                   // an operator or anything else
)

type sqlToken struct {
	kind tokenKind
	text string
	line int
}

// is reports whether the token is the given keyword.
func (t sqlToken) is(word string) bool { return t.kind == tokIdent && t.text == word }

// comment is a comment of SQL text: -- or /* */.
type comment struct {
	text string // without the comment markers
	line int
}

// lexSQL splits SQL text into tokens and comments. Lines are counted from
// firstLine. Text it cannot make sense of becomes tokOther; it never fails.
func lexSQL(src string, firstLine int) ([]sqlToken, []comment) {
	var (
		toks     []sqlToken
		comments []comment
		line     = firstLine
		i        = 0
	)
	count := func(s string) { line += strings.Count(s, "\n") }
	for i < len(src) {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			i++
		case c == '-' && i+1 < len(src) && src[i+1] == '-':
			end := strings.IndexByte(src[i:], '\n')
			if end < 0 {
				end = len(src) - i
			}
			comments = append(comments, comment{text: src[i+2 : i+end], line: line})
			i += end
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			// Comments of PostgreSQL nest.
			depth, j := 1, i+2
			for j < len(src) && depth > 0 {
				switch {
				case strings.HasPrefix(src[j:], "/*"):
					depth++
					j += 2
				case strings.HasPrefix(src[j:], "*/"):
					depth--
					j += 2
				default:
					j++
				}
			}
			body := src[i+2 : j]
			body = strings.TrimSuffix(body, "*/")
			comments = append(comments, comment{text: body, line: line})
			count(src[i:j])
			i = j
		case c == '\'':
			// An E'…' string takes backslash escapes.
			escapes := len(toks) > 0 && i > 0 && (src[i-1] == 'e' || src[i-1] == 'E') &&
				toks[len(toks)-1].kind == tokIdent && toks[len(toks)-1].text == "e"
			if escapes {
				toks = toks[:len(toks)-1]
			}
			j := i + 1
			for j < len(src) {
				if escapes && src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == '\'' {
					if j+1 < len(src) && src[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			j = min(j+1, len(src))
			toks = append(toks, sqlToken{kind: tokString, line: line})
			count(src[i:j])
			i = j
		case c == '"':
			j := i + 1
			var name strings.Builder
			for j < len(src) {
				if src[j] == '"' {
					if j+1 < len(src) && src[j+1] == '"' {
						name.WriteByte('"')
						j += 2
						continue
					}
					break
				}
				name.WriteByte(src[j])
				j++
			}
			j = min(j+1, len(src))
			toks = append(toks, sqlToken{kind: tokQuoted, text: name.String(), line: line})
			count(src[i:j])
			i = j
		case c == '$':
			j := i + 1
			if j < len(src) && isDigit(src[j]) {
				for j < len(src) && isDigit(src[j]) {
					j++
				}
				toks = append(toks, sqlToken{kind: tokParam, text: src[i:j], line: line})
				i = j
				break
			}
			for j < len(src) && isIdentByte(src[j]) && !isDigit(src[j]) {
				j++
			}
			if j < len(src) && src[j] == '$' {
				tag := src[i : j+1]
				end := strings.Index(src[j+1:], tag)
				bodyEnd, next := len(src), len(src)
				if end >= 0 {
					bodyEnd, next = j+1+end, j+1+end+len(tag)
				}
				toks = append(toks, sqlToken{kind: tokDollar, text: src[j+1 : bodyEnd], line: line})
				count(src[i:next])
				i = next
				break
			}
			toks = append(toks, sqlToken{kind: tokOther, text: "$", line: line})
			i++
		case isIdentStart(c):
			j := i + 1
			for j < len(src) && (isIdentByte(src[j]) || src[j] == '$') {
				j++
			}
			toks = append(toks, sqlToken{kind: tokIdent, text: strings.ToLower(src[i:j]), line: line})
			i = j
		case isDigit(c):
			j := i + 1
			for j < len(src) && (isDigit(src[j]) || src[j] == '.' || src[j] == '_' || src[j] == 'e' || src[j] == 'E') {
				j++
			}
			toks = append(toks, sqlToken{kind: tokNumber, text: src[i:j], line: line})
			i = j
		case c == '(' || c == ')' || c == ',' || c == ';' || c == '.':
			toks = append(toks, sqlToken{kind: tokPunct, text: string(c), line: line})
			i++
		default:
			toks = append(toks, sqlToken{kind: tokOther, text: string(c), line: line})
			i++
		}
	}
	return toks, comments
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}
func isIdentByte(c byte) bool { return isIdentStart(c) || isDigit(c) }

// isPunct reports whether the token is the punctuation p.
func isPunct(t sqlToken, p string) bool { return t.kind == tokPunct && t.text == p }

// splitStatements splits tokens at the semicolons that end statements.
// Semicolons inside a goose StatementBegin … StatementEnd block (given as
// ranges of lines) do not end it.
func splitStatements(toks []sqlToken, blocks [][2]int) [][]sqlToken {
	inBlock := func(line int) bool {
		for _, b := range blocks {
			if line > b[0] && line < b[1] {
				return true
			}
		}
		return false
	}
	var (
		out   [][]sqlToken
		start = 0
	)
	for i, t := range toks {
		if isPunct(t, ";") && !inBlock(t.line) {
			if i > start {
				out = append(out, toks[start:i])
			}
			start = i + 1
		}
	}
	if start < len(toks) {
		out = append(out, toks[start:])
	}
	return out
}

// upSection returns the text of a goose migration that is applied going
// up, with every other line blanked so that line numbers stay those of the
// file, and the line ranges of its StatementBegin … StatementEnd blocks. A
// file without goose annotations is all "up".
func upSection(src string) (string, [][2]int) {
	lines := strings.Split(src, "\n")
	annotated := false
	for _, l := range lines {
		if _, ok := gooseAnnotation(l); ok {
			annotated = true
			break
		}
	}
	if !annotated {
		return src, nil
	}
	up := false
	var (
		blocks [][2]int
		begin  = -1
	)
	for i, l := range lines {
		if a, ok := gooseAnnotation(l); ok {
			switch a {
			case "up":
				up = true
			case "down":
				up = false
			case "statementbegin":
				begin = i + 1
			case "statementend":
				if begin >= 0 {
					blocks = append(blocks, [2]int{begin, i + 1})
				}
				begin = -1
			}
			lines[i] = ""
			continue
		}
		if !up {
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n"), blocks
}

// gooseAnnotation reads a line of the form "-- +goose Up".
func gooseAnnotation(line string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "--")
	if !ok {
		return "", false
	}
	rest, ok = strings.CutPrefix(strings.TrimSpace(rest), "+goose")
	if !ok {
		return "", false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", false
	}
	return strings.ToLower(fields[0]), true
}

// --- migrations ---------------------------------------------------------------

// foreignKey is a foreign key as the migrations leave it.
type foreignKey struct {
	name     string // the name of the constraint, given or PostgreSQL's default
	from, to string // tables
	columns  []string
	targets  []string // the referenced columns; none when not given (the primary key)
	onDelete string   // "no action" when not given
	onUpdate string
	file     string
	line     int // of REFERENCES
	// before tells that the table it refers to did not exist yet when the
	// key was declared: it is created later, or never.
	before bool
}

// tableDef is a table as the migrations leave it.
type tableDef struct {
	name   string
	heldBy string // the module whose own migrations/ created it, or ""
	file   string
	line   int
}

// schema is the state the migrations build up, statement by statement.
type schema struct {
	tables  map[string]*tableDef
	order   []string // names of tables, in the order they were created
	keys    []*foreignKey
	unknown []finding // statements the check cannot tell about
}

func newSchema() *schema { return &schema{tables: map[string]*tableDef{}} }

// finding is something found at a place in a file, before the directives
// of that file are applied.
type finding struct {
	file    string
	line    int
	message string
}

// apply reads the "up" part of one migration file into the schema. heldBy
// is the module whose own migrations directory holds the file, or "".
func (s *schema) apply(file, src, heldBy string) {
	up, blocks := upSection(src)
	toks, _ := lexSQL(up, 1)
	for _, stmt := range splitStatements(toks, blocks) {
		s.statement(file, stmt, heldBy)
	}
}

// statement applies one statement.
func (s *schema) statement(file string, st []sqlToken, heldBy string) {
	if len(st) == 0 {
		return
	}
	cannotTell := func(why string) {
		s.unknown = append(s.unknown, finding{file: file, line: st[0].line, message: why})
	}
	// Code in a function body or a DO block may do anything.
	for _, t := range st {
		if t.kind == tokDollar && ddlInBody(t.text) {
			cannotTell("a function body or DO block in it creates, alters or drops tables, which the check does not read")
			return
		}
	}
	p := &cursor{toks: st}
	switch {
	case p.peek().is("create"):
		p.next()
		for p.peekAny("or", "replace", "temp", "temporary", "unlogged", "global", "local") {
			p.next()
		}
		if !p.accept("table") {
			return
		}
		p.acceptAll("if", "not", "exists")
		name, ok, why := p.tableName()
		if !ok {
			if why != "" {
				cannotTell(why)
			}
			return
		}
		if _, exists := s.tables[name]; !exists {
			s.tables[name] = &tableDef{name: name, heldBy: heldBy, file: file, line: st[0].line}
			s.order = append(s.order, name)
		}
		if isPunct(p.peek(), "(") {
			for _, element := range p.group() {
				s.tableElement(file, name, element, cannotTell)
			}
		}
	case p.peek().is("alter"):
		p.next()
		if !p.accept("table") {
			return
		}
		p.acceptAll("if", "exists")
		p.accept("only")
		name, ok, why := p.tableName()
		if !ok {
			if why != "" {
				cannotTell(why)
			}
			return
		}
		for _, action := range splitTop(p.rest()) {
			s.alterAction(file, name, action, cannotTell)
		}
	case p.peek().is("drop"):
		p.next()
		if !p.accept("table") {
			return
		}
		p.acceptAll("if", "exists")
		for {
			name, ok, why := p.tableName()
			if !ok {
				if why != "" {
					cannotTell(why)
				}
				return
			}
			s.drop(name)
			if !isPunct(p.peek(), ",") {
				return
			}
			p.next()
		}
	case p.peek().is("select"):
		// SELECT … INTO new_table creates a table.
		depth := 0
		for _, t := range st {
			switch {
			case isPunct(t, "("):
				depth++
			case isPunct(t, ")"):
				depth--
			case depth == 0 && t.is("into"):
				cannotTell("SELECT … INTO creates a table, which the check does not read")
				return
			}
		}
	}
}

// ddlInBody reports whether the body of a function or DO block changes
// tables or foreign keys.
func ddlInBody(body string) bool {
	toks, _ := lexSQL(body, 1)
	for i, t := range toks {
		if t.is("references") {
			return true
		}
		if (t.is("create") || t.is("alter") || t.is("drop")) && i+1 < len(toks) && toks[i+1].is("table") {
			return true
		}
	}
	return false
}

// tableElement reads one element of CREATE TABLE (…): a column or a
// table constraint.
func (s *schema) tableElement(file, table string, el []sqlToken, cannotTell func(string)) {
	p := &cursor{toks: el}
	constraint := ""
	if p.accept("constraint") {
		constraint = p.identifier()
	}
	if p.peek().is("foreign") {
		s.foreignKeyConstraint(file, table, constraint, p, cannotTell)
		return
	}
	if constraint != "" || p.peekAny("primary", "unique", "check", "exclude", "like") {
		return
	}
	column := p.identifier()
	s.columnReferences(file, table, column, p, cannotTell)
}

// columnReferences reads the REFERENCES of a column definition, if it has
// one, with an optional CONSTRAINT name in front.
func (s *schema) columnReferences(file, table, column string, p *cursor, cannotTell func(string)) {
	constraint := ""
	for !p.done() {
		t := p.next()
		switch {
		case t.is("constraint"):
			constraint = p.identifier()
		case t.is("references"):
			name := constraint
			if name == "" {
				name = defaultKeyName(table, []string{column})
			}
			s.references(file, table, name, []string{column}, t.line, p, cannotTell)
			constraint = ""
		case isPunct(t, "("):
			p.skipGroup()
		}
	}
}

// foreignKeyConstraint reads FOREIGN KEY (columns) REFERENCES … .
func (s *schema) foreignKeyConstraint(file, table, constraint string, p *cursor, cannotTell func(string)) {
	p.next() // foreign
	p.accept("key")
	var columns []string
	if isPunct(p.peek(), "(") {
		for _, c := range p.group() {
			if len(c) > 0 {
				columns = append(columns, name(c[0]))
			}
		}
	}
	for !p.done() {
		t := p.next()
		if t.is("references") {
			if constraint == "" {
				constraint = defaultKeyName(table, columns)
			}
			s.references(file, table, constraint, columns, t.line, p, cannotTell)
			return
		}
	}
}

// references reads the target and the actions after REFERENCES.
func (s *schema) references(file, table, constraint string, columns []string, line int, p *cursor, cannotTell func(string)) {
	target, ok, why := p.tableName()
	if !ok {
		if why == "" {
			why = "a foreign key whose target the check cannot read"
		}
		cannotTell(why)
		return
	}
	var targets []string
	for _, el := range p.group() {
		if len(el) == 1 && (el[0].kind == tokIdent || el[0].kind == tokQuoted) {
			targets = append(targets, name(el[0]))
		} else {
			targets = append(targets, "?")
		}
	}
	key := &foreignKey{name: constraint, from: table, to: target, columns: columns, targets: targets,
		onDelete: "no action", onUpdate: "no action", file: file, line: line, before: s.tables[target] == nil && target != table}
	for !p.done() {
		t := p.peek()
		switch {
		case t.is("match"):
			p.next()
			p.next()
		case t.is("on"):
			p.next()
			event := p.next()
			action := p.action()
			if event.is("delete") {
				key.onDelete = action
			} else if event.is("update") {
				key.onUpdate = action
			}
		default:
			s.keys = append(s.keys, key)
			return
		}
	}
	s.keys = append(s.keys, key)
}

// alterAction applies one action of ALTER TABLE name ….
func (s *schema) alterAction(file, table string, action []sqlToken, cannotTell func(string)) {
	p := &cursor{toks: action}
	switch {
	case p.accept("add"):
		constraint := ""
		if p.accept("constraint") {
			constraint = p.identifier()
		}
		if p.peek().is("foreign") {
			s.foreignKeyConstraint(file, table, constraint, p, cannotTell)
			return
		}
		if constraint != "" || p.peekAny("primary", "unique", "check", "exclude") {
			return
		}
		p.accept("column")
		p.acceptAll("if", "not", "exists")
		column := p.identifier()
		s.columnReferences(file, table, column, p, cannotTell)
	case p.accept("drop"):
		if p.accept("constraint") {
			p.acceptAll("if", "exists")
			s.dropKey(table, p.identifier())
			return
		}
		if p.peekAny("not", "default", "identity", "expression") {
			return
		}
		p.accept("column")
		p.acceptAll("if", "exists")
		column := p.identifier()
		kept := s.keys[:0]
		for _, k := range s.keys {
			if k.from != table || !slices.Contains(k.columns, column) {
				kept = append(kept, k)
			}
		}
		s.keys = kept
	case p.accept("rename"):
		switch {
		case p.accept("to"):
			to, ok, why := p.tableName()
			if !ok {
				if why == "" {
					why = "a rename the check cannot read"
				}
				cannotTell(why)
				return
			}
			s.rename(table, to)
		case p.accept("constraint"):
			from := p.identifier()
			p.accept("to")
			to := p.identifier()
			for _, k := range s.keys {
				if k.from == table && k.name == from {
					k.name = to
				}
			}
		default:
			p.accept("column")
			from := p.identifier()
			p.accept("to")
			to := p.identifier()
			for _, k := range s.keys {
				if k.from == table {
					for i, c := range k.columns {
						if c == from {
							k.columns[i] = to
						}
					}
				}
			}
		}
	case p.accept("set"):
		if p.accept("schema") {
			cannotTell("ALTER TABLE … SET SCHEMA moves a table out of the schema the check reads")
		}
	}
}

func (s *schema) drop(table string) {
	if _, ok := s.tables[table]; ok {
		delete(s.tables, table)
		for i, n := range s.order {
			if n == table {
				s.order = append(s.order[:i], s.order[i+1:]...)
				break
			}
		}
	}
	kept := s.keys[:0]
	for _, k := range s.keys {
		if k.from != table && k.to != table {
			kept = append(kept, k)
		}
	}
	s.keys = kept
}

func (s *schema) dropKey(table, name string) {
	kept := s.keys[:0]
	for _, k := range s.keys {
		if k.from != table || k.name != name {
			kept = append(kept, k)
		}
	}
	s.keys = kept
}

func (s *schema) rename(from, to string) {
	if t, ok := s.tables[from]; ok {
		delete(s.tables, from)
		t.name = to
		s.tables[to] = t
		for i, n := range s.order {
			if n == from {
				s.order[i] = to
			}
		}
	}
	for _, k := range s.keys {
		if k.from == from {
			k.from = to
		}
		if k.to == from {
			k.to = to
		}
	}
}

// defaultKeyName is the name PostgreSQL gives a foreign key without one:
// table_column1_column2_fkey, both parts shortened to fit 63 bytes the way
// PostgreSQL shortens them.
func defaultKeyName(table string, columns []string) string {
	const maxName, label = 63, "fkey"
	name1, name2 := table, strings.Join(columns, "_")
	available := maxName - len(label) - 1
	if name2 != "" {
		available--
	}
	l1, l2 := len(name1), len(name2)
	for l1+l2 > available {
		if l1 > l2 {
			l1--
		} else {
			l2--
		}
	}
	out := name1[:l1]
	if name2 != "" {
		out += "_" + name2[:l2]
	}
	return out + "_" + label
}

// name is the name a token stands for: an unquoted name lower-cased, a
// quoted one as written.
func name(t sqlToken) string { return t.text }

// cursor walks the tokens of one statement.
type cursor struct {
	toks []sqlToken
	i    int
}

func (p *cursor) done() bool { return p.i >= len(p.toks) }

func (p *cursor) peek() sqlToken {
	if p.done() {
		return sqlToken{kind: tokOther}
	}
	return p.toks[p.i]
}

func (p *cursor) next() sqlToken {
	t := p.peek()
	if !p.done() {
		p.i++
	}
	return t
}

func (p *cursor) peekAny(words ...string) bool {
	for _, w := range words {
		if p.peek().is(w) {
			return true
		}
	}
	return false
}

// accept consumes the keyword if it comes next.
func (p *cursor) accept(word string) bool {
	if p.peek().is(word) {
		p.i++
		return true
	}
	return false
}

// acceptAll consumes the keywords if all of them come next, in order.
func (p *cursor) acceptAll(words ...string) bool {
	for k, w := range words {
		if p.i+k >= len(p.toks) || !p.toks[p.i+k].is(w) {
			return false
		}
	}
	p.i += len(words)
	return true
}

func (p *cursor) rest() []sqlToken { return p.toks[p.i:] }

// identifier consumes a name, or returns "" when none comes next.
func (p *cursor) identifier() string {
	t := p.peek()
	if t.kind == tokIdent || t.kind == tokQuoted {
		p.i++
		return name(t)
	}
	return ""
}

// tableName consumes a possibly schema-qualified table name. A name in a
// schema other than public is not read: why says so.
func (p *cursor) tableName() (string, bool, string) {
	first := p.identifier()
	if first == "" {
		return "", false, ""
	}
	if !isPunct(p.peek(), ".") {
		return first, true, ""
	}
	p.next()
	second := p.identifier()
	if second == "" {
		return "", false, ""
	}
	if first != "public" {
		return "", false, "the table " + first + "." + second + " is in the schema " + first + "; the check reads the tables of the schema public only"
	}
	return second, true, ""
}

// action reads the action of ON DELETE / ON UPDATE, lower-cased: cascade,
// restrict, no action, set null, set default.
func (p *cursor) action() string {
	first := p.next()
	switch {
	case first.is("no") || first.is("set"):
		second := p.next()
		if isPunct(p.peek(), "(") {
			p.skipGroup()
		}
		return first.text + " " + second.text
	}
	return first.text
}

// group consumes a parenthesised group and returns its elements, split at
// the commas of its top level.
func (p *cursor) group() [][]sqlToken {
	if !isPunct(p.peek(), "(") {
		return nil
	}
	start := p.i + 1
	p.skipGroup()
	end := p.i - 1
	if end < start {
		return nil
	}
	return splitTop(p.toks[start:end])
}

// skipGroup consumes a parenthesised group, nested groups included.
func (p *cursor) skipGroup() {
	depth := 0
	for !p.done() {
		t := p.next()
		switch {
		case isPunct(t, "("):
			depth++
		case isPunct(t, ")"):
			depth--
			if depth == 0 {
				return
			}
		}
	}
}

// splitTop splits tokens at the commas outside parentheses.
func splitTop(toks []sqlToken) [][]sqlToken {
	var (
		out   [][]sqlToken
		depth int
		start int
	)
	for i, t := range toks {
		switch {
		case isPunct(t, "("):
			depth++
		case isPunct(t, ")"):
			depth--
		case isPunct(t, ",") && depth == 0:
			out = append(out, toks[start:i])
			start = i + 1
		}
	}
	return append(out, toks[start:])
}

// --- queries ------------------------------------------------------------------

// tableRef is a table named by a query.
type tableRef struct {
	table   string
	keyword string // from, join, into, update
	line    int
}

// clauseWords end a FROM list or stand where an alias could.
var clauseWords = map[string]bool{
	"where": true, "join": true, "left": true, "right": true, "inner": true, "outer": true, "full": true,
	"cross": true, "natural": true, "on": true, "using": true, "group": true, "order": true, "limit": true,
	"offset": true, "for": true, "union": true, "except": true, "intersect": true, "having": true,
	"window": true, "returning": true, "set": true, "values": true, "select": true, "as": true,
	"fetch": true, "tablesample": true, "lateral": true, "only": true, "default": true,
}

// sqlStart are the words a text must start with to be read as a query.
var sqlStart = map[string]bool{
	"select": true, "insert": true, "update": true, "delete": true, "with": true, "merge": true,
	"join": true, "left": true, "right": true, "inner": true, "full": true, "cross": true, "natural": true,
}

// looksLikeSQL reports whether the tokens start like a query or like a
// JOIN clause handed to a query builder.
func looksLikeSQL(toks []sqlToken) bool {
	return len(toks) > 0 && toks[0].kind == tokIdent && sqlStart[toks[0].text]
}

// tableRefs finds the tables a query names after FROM, JOIN, INTO and
// UPDATE (DELETE FROM is FROM). Names of common table expressions are not
// tables; neither is what follows FROM inside a call such as
// EXTRACT(… FROM …), nor a function after FROM.
func tableRefs(toks []sqlToken) []tableRef {
	ctes := map[string]bool{}
	for i := 0; i+2 < len(toks); i++ {
		if (toks[i].kind == tokIdent || toks[i].kind == tokQuoted) && toks[i+1].is("as") && isPunct(toks[i+2], "(") {
			ctes[toks[i].text] = true
		}
		if (toks[i].kind == tokIdent || toks[i].kind == tokQuoted) && toks[i+1].is("as") && toks[i+2].is("materialized") {
			ctes[toks[i].text] = true
		}
	}
	// query[d] tells whether the parentheses at depth d hold a query rather
	// than the arguments of a call.
	query := []bool{true}
	var refs []tableRef
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case isPunct(t, "("):
			isQuery := i+1 < len(toks) && (toks[i+1].is("select") || toks[i+1].is("with") || toks[i+1].is("values"))
			query = append(query, isQuery)
			continue
		case isPunct(t, ")"):
			if len(query) > 1 {
				query = query[:len(query)-1]
			}
			continue
		}
		if !query[len(query)-1] || t.kind != tokIdent {
			continue
		}
		switch t.text {
		case "from", "join", "into", "update":
		default:
			continue
		}
		// Prose that starts like a query: "select from users failed" has
		// no select list, "update users when …" no SET; IS DISTINCT FROM
		// compares values.
		if t.text == "from" && i > 0 && (toks[i-1].is("select") || toks[i-1].is("distinct")) {
			continue
		}
		if t.text == "update" && !setFollows(toks[i+1:]) {
			continue
		}
		p := &cursor{toks: toks, i: i + 1}
		for p.peekAny("only", "lateral") {
			p.next()
		}
		for {
			nameTok := p.peek()
			table, ok, _ := p.tableName()
			if !ok || clauseWords[table] {
				break
			}
			// A function call after FROM or JOIN; a column list after INTO.
			if isPunct(p.peek(), "(") && t.text != "into" {
				break
			}
			if !ctes[table] {
				refs = append(refs, tableRef{table: table, keyword: t.text, line: nameTok.line})
			}
			if t.text != "from" {
				break
			}
			// FROM a, b: an optional alias, then a comma and the next table.
			p.accept("as")
			if alias := p.peek(); alias.kind == tokIdent && !clauseWords[alias.text] || alias.kind == tokQuoted {
				p.next()
			}
			if !isPunct(p.peek(), ",") {
				break
			}
			p.next()
		}
	}
	return refs
}

// setFollows reports whether the tokens after UPDATE are a table, an
// optional alias and SET.
func setFollows(toks []sqlToken) bool {
	p := &cursor{toks: toks}
	p.accept("only")
	if _, ok, _ := p.tableName(); !ok {
		return false
	}
	p.accept("as")
	if p.peek().is("set") {
		return true
	}
	p.identifier()
	return p.peek().is("set")
}
