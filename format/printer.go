package format

import (
	"strings"
	"unicode/utf8"

	"github.com/ensamuel7/dex/token"
)

// printer lays the token stream out. Everything it needs to know about shape —
// which brace opens a block rather than a literal, which `<` opens a type
// argument list rather than a comparison, where one statement ends and the next
// begins — is decided once in classify and then only read.
type printer struct {
	it       []item
	match    []int  // opener <-> closer, -1 when unmatched
	block    []bool // for a brace: a block rather than a literal
	generic  []bool // for < and >: a type argument list rather than a comparison
	boundary []bool // a new segment starts at this index
	segStart []int  // index of the first token of this token's segment

	buf        strings.Builder
	col        int
	reserve    int // columns owed to punctuation not yet written, such as a trailing comma
	lineIndent int
	needIndent bool
}

func newPrinter(items []item) *printer {
	p := &printer{
		it:       items,
		match:    make([]int, len(items)),
		block:    make([]bool, len(items)),
		generic:  make([]bool, len(items)),
		boundary: make([]bool, len(items)),
		segStart: make([]int, len(items)),
	}
	for i := range p.match {
		p.match[i] = -1
	}
	return p
}

// A segment is the run of tokens that wants to live on one line: a statement, a
// declaration's header up to and including its opening brace, a closing brace,
// a comment. Breaks inside one are the formatter's business; breaks between two
// are not negotiable.
func (p *printer) run() string {
	p.classify()

	n := len(p.it)
	if n == 0 {
		return ""
	}

	indent := 0
	prevEnd := -1
	i := 0
	for i < n {
		if p.it[i].kind == token.TokenRBrace && p.block[i] {
			indent -= IndentWidth
			if indent < 0 {
				indent = 0
			}
		}

		end := p.segmentEnd(i)

		if prevEnd < 0 {
			p.lineIndent = indent
			p.needIndent = true
		} else {
			p.separate(prevEnd, i, indent)
		}

		p.segment(i, end, indent+IndentWidth)

		last := end - 1
		for last > i && p.it[last].kind == token.TokenComment {
			last--
		}
		if p.it[last].kind == token.TokenLBrace && p.block[last] {
			indent += IndentWidth
		}

		prevEnd = end - 1
		i = end
	}

	out := strings.TrimRight(p.buf.String(), " \t\n")
	if out == "" {
		return ""
	}
	return out + "\n"
}

func (p *printer) segmentEnd(lo int) int {
	for j := lo + 1; j < len(p.it); j++ {
		if p.boundary[j] {
			return j
		}
	}
	return len(p.it)
}

// separate emits what goes between two segments: a space when they belong on
// one line after all, otherwise a newline, and a blank line where the author
// left one or where a top-level declaration needs the air.
func (p *printer) separate(prevIdx, curIdx, indent int) {
	prev, cur := p.it[prevIdx], p.it[curIdx]

	if cur.kind == token.TokenComment && cur.line == prev.end {
		p.write(" ")
		return
	}
	if prev.kind == token.TokenRBrace && p.block[prevIdx] && continuesBlock(cur.kind) {
		p.write(" ")
		return
	}

	blank := cur.line-prev.end >= 2
	if prev.kind == token.TokenLBrace && p.block[prevIdx] {
		blank = false
	}
	if cur.kind == token.TokenRBrace && p.block[curIdx] {
		blank = false
	}
	if p.wantsBlankBefore(prevIdx, curIdx, indent) || p.closesStatementBlock(prevIdx, curIdx) {
		blank = true
	}

	p.newline(indent)
	if blank {
		p.buf.WriteByte('\n')
	}
}

// wantsBlankBefore adds the blank line a reader needs and the author may not
// have left: one before every top-level declaration, and one after the import
// block. A comment directly above a declaration belongs to it, so the blank
// goes above the comment rather than between the two.
func (p *printer) wantsBlankBefore(prevIdx, curIdx, indent int) bool {
	if indent != 0 {
		return false
	}
	if prev := p.it[prevIdx].kind; prev == token.TokenComment || prev == token.TokenAnnotation {
		return false
	}
	if p.it[p.segStart[prevIdx]].kind == token.TokenImport && p.it[curIdx].kind != token.TokenImport {
		return !p.commentsJoinImports(curIdx)
	}
	if p.it[curIdx].kind == token.TokenConst && p.it[p.segStart[prevIdx]].kind == token.TokenConst {
		// A run of related constants is written as a run on purpose. Only
		// declarations with bodies get the air whether they asked for it or not.
		return false
	}
	if p.it[curIdx].kind == token.TokenComment {
		// A comment above a declaration belongs to it, so the air goes above
		// the comment rather than between the comment and what it describes.
		for k := curIdx + 1; k < len(p.it); k++ {
			if p.it[k].kind == token.TokenComment {
				continue
			}
			return declStart(p.it[k].kind)
		}
		return false
	}
	return declStart(p.it[curIdx].kind)
}

// commentsJoinImports reports whether the comments starting at i, directly
// under an import, are part of the import group: a commented-out import is
// still one of the group, whether more imports follow it or a blank line does.
func (p *printer) commentsJoinImports(i int) bool {
	if p.it[i].kind != token.TokenComment {
		return false
	}
	k := i
	for k+1 < len(p.it) && p.it[k+1].kind == token.TokenComment {
		k++
	}
	if k+1 >= len(p.it) || p.it[k+1].kind == token.TokenImport {
		return true
	}
	return p.it[k+1].line-p.it[k].end >= 2
}

func (p *printer) closesStatementBlock(prevIdx, curIdx int) bool {
	if p.it[prevIdx].kind != token.TokenRBrace || !p.block[prevIdx] {
		return false
	}
	switch p.it[curIdx].kind {
	case token.TokenRBrace, token.TokenCase, token.TokenDefault:
		return false
	}
	return true
}

func declStart(k token.TokenKind) bool {
	switch k {
	case token.TokenFn, token.TokenFunction, token.TokenStruct, token.TokenEnum,
		token.TokenInterface, token.TokenConst, token.TokenAnnotation,
		token.TokenPublic, token.TokenPrivate:
		return true
	}
	return false
}

func continuesBlock(k token.TokenKind) bool {
	switch k {
	case token.TokenElse, token.TokenCatch, token.TokenFinally:
		return true
	}
	return false
}

// segment prints [lo,hi) on one line if it fits, and otherwise breaks it. cont
// is the indent its continuation lines take — one level in from the statement
// when the statement is being broken up, and the current level when the caller
// has already indented, so that the operands of one expression line up with
// each other instead of stepping right once per nesting level.
func (p *printer) segment(lo, hi, cont int) {
	if links := p.chainLinks(lo, hi); p.alwaysBreaks(lo, hi, links) {
		p.chain(lo, hi, links)
		return
	}
	if p.cursor()+p.flatWidth(lo, hi)+p.reserve <= LineWidth {
		p.flat(lo, hi)
		return
	}
	p.broken(lo, hi, cont)
}

func (p *printer) flat(lo, hi int) {
	for k := lo; k < hi; k++ {
		if k > lo && p.space(k) {
			p.write(" ")
		}
		p.write(p.it[k].text)
	}
}

func (p *printer) flatWidth(lo, hi int) int {
	w, widest := 0, 0
	for k := lo; k < hi; k++ {
		// A line comment runs to the end of the line, so nothing after one can
		// share it: a run with a comment anywhere but last never fits.
		if p.it[k].kind == token.TokenComment && k < hi-1 {
			return LineWidth * 4
		}
		if k > lo && p.space(k) {
			w++
		}
		// A multi-line raw string ends the line it opens on: what has to fit is
		// the text up to its first line break, then its last line and what follows.
		if text := p.it[k].text; strings.Contains(text, "\n") {
			widest = max(widest, w+utf8.RuneCountInString(text[:strings.Index(text, "\n")]))
			w = utf8.RuneCountInString(text[strings.LastIndex(text, "\n")+1:])
			continue
		}
		w += p.it[k].width()
	}
	return max(widest, w)
}

// broken prints a segment too wide for one line. Where it breaks is decided
// entirely by what fits, never by where the author happened to press return:
// the layout of a statement is a function of the statement, so two people
// writing the same code get the same file back.
//
// The order is the one that keeps the most meaning: split at the loosest-binding
// operator in the statement first, because that is the seam a reader already
// sees, then at the dots of a method chain, which is the next one, and only then
// open up the bracketed groups.
func (p *printer) broken(lo, hi, cont int) {
	if ops := p.loosestOps(lo, hi); len(ops) > 0 && !p.preferGroup(ops[0], hi, cont) {
		start := lo
		for _, op := range ops {
			p.segment(start, op+1, cont)
			p.newline(cont)
			start = op + 1
		}
		p.segment(start, hi, cont)
		return
	}

	if links := p.chainLinks(lo, hi); p.breaksAsChain(lo, hi, links) {
		p.chain(lo, hi, links)
		return
	}

	for k := lo; k < hi; {
		// After a comment the line has already been ended, so nothing separates.
		// A comment the author wrote on a line of its own stays on one.
		if k > lo && p.it[k].kind == token.TokenComment && p.it[k-1].kind != token.TokenComment &&
			p.it[k].line > p.it[k-1].end {
			p.newline(cont)
		} else if k > lo && p.space(k) && p.it[k-1].kind != token.TokenComment {
			p.write(" ")
		}

		if p.it[k].kind == token.TokenComment {
			p.write(p.it[k].text)
			if k+1 < hi {
				p.newline(cont)
			}
			k++
			continue
		}

		j := p.match[k]
		if !isOpener(p.it[k].kind) || j < 0 || j >= hi {
			p.write(p.it[k].text)
			k++
			continue
		}

		switch {
		case p.staysFlat(k, j, hi):
			p.flat(k, j+1)
		case p.hugged(k, j):
			// A call whose only argument is a literal or a lambda keeps the
			// brackets together — `f({` ... `})` — rather than indenting the
			// argument one level for nothing.
			p.write(p.it[k].text)
			inner := p.match[k] - 1
			p.expand(k+1, inner, p.elements(k+1, inner))
			p.write(p.it[j].text)
		default:
			p.expand(k, j, p.elements(k, j))
		}
		k = j + 1
	}
}

// staysFlat decides whether a group can be left on one line. The measurement
// runs to the end of the segment rather than to the group's own closing
// bracket, because what follows the group shares the line with it: a parameter
// list that fits exactly leaves `): void {` hanging past the margin.
//
// The exception is a group with a later group to open. Expanding that one may
// be all the line needs, and expanding both when one would do is how a short
// call ends up spread over five lines.
func (p *printer) staysFlat(open, close, hi int) bool {
	if p.cursor()+p.flatWidth(open, hi)+p.reserve <= LineWidth {
		return true
	}
	// Opening this group cannot rescue the line: what precedes the bracket is
	// already past the margin, so breaking after it buys nothing and costs two
	// lines. `newCertificationController(` is the real case.
	if p.cursor()+1 > LineWidth {
		return true
	}
	if p.cursor()+p.flatWidth(open, close+1)+p.reserve > LineWidth {
		return false
	}
	for k := close + 1; k < hi; k++ {
		if isOpener(p.it[k].kind) && p.match[k] < hi && len(p.elements(k, p.match[k])) > 1 {
			return true
		}
	}
	return false
}

// preferGroup decides between the two ways to lay out an assignment that does
// not fit: break after the `=`, or keep the right-hand side on the line and
// open up a group inside it. The second reads better whenever there is a group
// to open, because the name and what it is being given stay on one line:
//
//	let obj: string = json.encode({
//	    message: "hi"
//	})
//
// rather than an `=` left hanging at the end of a line. With no group to open —
// a long arithmetic expression, say — there is nothing to prefer and the break
// after the operator is the only one available.
func (p *printer) preferGroup(op, hi, cont int) bool {
	if p.opPrecedence(op) != 1 {
		return false
	}
	// A query written as a multi-line raw string lays itself out: breaking
	// after the `=` or at the `+` joining it to a fragment narrows none of its
	// lines, so it stays as written.
	if k := op + 1; k < hi && p.it[k].kind == token.TokenTag && strings.Contains(p.it[k].text, "\n") {
		return true
	}
	// A hugged group reads better kept on the line whatever else would fit,
	// because the brackets stay with the call they belong to.
	for k := op + 1; k < hi; k++ {
		if isOpener(p.it[k].kind) && p.match[k] > k+1 && p.match[k] < hi && p.hugged(k, p.match[k]) {
			return true
		}
	}
	// So does a method chain: `let q = from("t")` keeps the name with what it
	// is given, and the links go one per line below it, instead of `let q =`
	// left hanging above the whole chain.
	if p.breaksAsChain(op+1, hi, p.chainLinks(op+1, hi)) {
		return true
	}
	// Otherwise the right-hand side going to its own line is the better of the
	// two breaks whenever it fits there. Opening a group instead spreads a call
	// whose arguments are three short names over five lines while the line
	// above it is still the long one.
	if cont+p.flatWidth(op+1, hi)+p.reserve <= LineWidth {
		return false
	}
	for k := op + 1; k < hi; k++ {
		if !isOpener(p.it[k].kind) || p.match[k] <= k+1 || p.match[k] >= hi {
			continue
		}
		// Only a group worth opening counts: a comma list, or a sole literal or
		// lambda that can be hugged. A call with one short argument is neither,
		// and opening it strands that argument on a line of its own while the
		// line above is still too long.
		if len(p.elements(k, p.match[k])) > 1 || p.hugged(k, p.match[k]) {
			return true
		}
	}
	return false
}

// chainLinks returns where each link of a method chain starts in [lo,hi): the
// `.` of every `.name(` at bracket depth 0 that follows a call or an index.
//
// What comes before the first link is the chain's head, and the head is never
// split: in `q.from("books").where(..)` the first dot follows an identifier, so
// `q.from("books")` is the head, and a module qualifier or a field access
// (`q.col`, `self.cols`) is never mistaken for a link.
//
// Comments between two links belong to the link after them, so a link starts
// at the first comment on a line of its own above its dot. A comment on the
// same line as the end of the previous link stays with that link.
func (p *printer) chainLinks(lo, hi int) []int {
	var links []int
	depth := 0
	for k := lo; k < hi; k++ {
		switch {
		case isOpener(p.it[k].kind):
			depth++
		case isCloser(p.it[k].kind):
			depth--
		case depth == 0 && k > lo && k+2 < hi && p.it[k].kind == token.TokenDot:
			j := k - 1
			for j > lo && p.it[j].kind == token.TokenComment {
				j--
			}
			prev := p.it[j].kind
			if (prev == token.TokenRParen || prev == token.TokenRBracket) &&
				p.it[k+1].kind == token.TokenIdent && p.it[k+2].kind == token.TokenLParen {
				start := j + 1
				if start < k && p.it[start].line == p.it[j].end {
					start++
				}
				links = append(links, start)
			}
		}
	}
	return links
}

// breaksAsChain decides whether a segment that does not fit is laid out one
// link per line. A comment between the links settles it even for a single
// link: the comment needs a line of its own, and that line has to be inside the
// chain, at its indent, for the link after it to read as part of it.
func (p *printer) breaksAsChain(lo, hi int, links []int) bool {
	if len(links) >= MinChainLinks {
		return true
	}
	if len(links) == 0 {
		return false
	}
	depth := 0
	for k := lo; k < hi; k++ {
		switch {
		case isOpener(p.it[k].kind):
			depth++
		case isCloser(p.it[k].kind):
			depth--
		case depth == 0 && p.it[k].kind == token.TokenComment && p.codeAfter(k, hi):
			return true
		}
	}
	return false
}

// alwaysBreaks reports whether a chain is broken one call per line even though
// it fits. It must make MinChainCalls calls, counting a head that ends in a
// call; it must be the whole value of a statement — the statement itself, or
// what follows its `=` or `return` — so a chain inside an argument list, or
// behind a `!` or an operator, is left to fit; and some call after the head
// must take arguments, so `table.foreignId("id").constrained().cascadeOnDelete()`
// stays a line, as such a modifier list is read.
func (p *printer) alwaysBreaks(lo, hi int, links []int) bool {
	if len(links) == 0 || p.segStart[lo] != lo || p.calls(lo, links) < MinChainCalls || !p.linkTakesArgs(links) {
		return false
	}
	// A segment that opens or continues a lambda's body holds only part of
	// its statement, and breaking that part leaves the body at the wrong indent.
	if isCloser(p.it[lo].kind) || (p.it[hi-1].kind == token.TokenLBrace && p.block[hi-1]) {
		return false
	}
	start := lo
	depth := 0
	for k := lo; k < links[0]; k++ {
		switch {
		case isOpener(p.it[k].kind):
			depth++
		case isCloser(p.it[k].kind):
			depth--
		case depth == 0 && (p.opPrecedence(k) == 1 || p.it[k].kind == token.TokenReturn):
			start = k + 1
		}
	}
	if isPrefixOperator(p, start) {
		return false
	}
	depth = 0
	for k := start; k < hi; k++ {
		switch {
		case isOpener(p.it[k].kind):
			depth++
		case isCloser(p.it[k].kind):
			depth--
		case depth == 0 && p.opPrecedence(k) > 0:
			return false
		}
	}
	return true
}

func (p *printer) linkTakesArgs(links []int) bool {
	for _, start := range links {
		k := start
		for p.it[k].kind != token.TokenDot {
			k++
		}
		if p.it[k+3].kind != token.TokenRParen {
			return true
		}
	}
	return false
}

// calls counts the calls in a chain: one per link, and one more when the head
// itself ends in a call, as `query.table("t")` and `build()` do and `self.rows`
// does not.
func (p *printer) calls(lo int, links []int) int {
	n := len(links)
	j := links[0] - 1
	for j > lo && p.it[j].kind == token.TokenComment {
		j--
	}
	if p.it[j].kind == token.TokenRParen {
		if open := p.match[j]; open > lo && p.callsOrIndexes(open-1) {
			n++
		}
	}
	return n
}

// chain lays out a method chain that does not fit: the head stays where it is,
// and each link starts a line of its own, one level in from the line the head
// is on, the way a builder API is written in its own documentation:
//
//	let byAuthor: q.Query = q.from("books")
//	    .columns(["title"])
//	    .where(q.col("author_name").eq(q.param("who")))
//	    .build(LITE)
//
// The indent is taken from the head's line rather than from the continuation
// indent the caller passes, because inside an expanded argument list that is
// the argument's own column, and links there would line up with the head as if
// they were further arguments.
//
// A link that is too wide on its own line is laid out by the same rules as any
// other segment, so its arguments open beneath it. Only the last link shares a
// line with whatever the caller owes after the chain, such as a trailing comma.
func (p *printer) chain(lo, hi int, links []int) {
	linkIndent := p.lineIndent + IndentWidth
	owed := p.reserve
	p.reserve = 0
	p.segment(lo, links[0], linkIndent)
	for i, start := range links {
		end := hi
		if i+1 < len(links) {
			end = links[i+1]
		} else {
			p.reserve = owed
		}
		p.newline(linkIndent)
		p.segment(start, end, linkIndent)
	}
}

// hugged reports whether a group holds exactly one element and that element is
// itself one bracketed group, which is the shape worth keeping tight.
func (p *printer) hugged(open, close int) bool {
	elems := p.elements(open, close)
	if len(elems) != 1 {
		return false
	}
	el := elems[0]
	return isOpener(p.it[el.lo].kind) && p.match[el.lo] == el.hi-1 && el.hi-1 > el.lo+1
}

// loosestOps returns the positions of the lowest-precedence binary operators
// sitting at the top level of [lo,hi) — the ones to break at. An operator that
// is prefix rather than infix has no left operand to break away from, and a `<`
// or `>` that turned out to be a type argument list is not an operator at all.
func (p *printer) loosestOps(lo, hi int) []int {
	best := 0
	depth := 0
	for k := lo; k < hi; k++ {
		switch {
		case isOpener(p.it[k].kind):
			depth++
		case isCloser(p.it[k].kind):
			depth--
		case depth == 0 && k > lo:
			if prec := p.opPrecedence(k); prec > 0 && (best == 0 || prec < best) {
				best = prec
			}
		}
	}
	if best == 0 {
		return nil
	}

	var ops []int
	depth = 0
	for k := lo; k < hi; k++ {
		switch {
		case isOpener(p.it[k].kind):
			depth++
		case isCloser(p.it[k].kind):
			depth--
		case depth == 0 && k > lo && p.opPrecedence(k) == best:
			// Nothing follows the last operator in the range, so breaking after
			// it would leave a dangling line.
			if p.codeAfter(k, hi) {
				ops = append(ops, k)
			}
		}
	}
	return ops
}

func (p *printer) codeAfter(k, hi int) bool {
	for j := k + 1; j < hi; j++ {
		if p.it[j].kind != token.TokenComment {
			return true
		}
	}
	return false
}

func (p *printer) opPrecedence(i int) int {
	if p.generic[i] {
		return 0
	}
	if isPrefixOperator(p, i) {
		return 0
	}
	switch p.it[i].kind {
	case token.TokenAssign, token.TokenPlusAssign, token.TokenMinusAssign,
		token.TokenStarAssign, token.TokenSlashAssign, token.TokenModAssign,
		token.TokenFatArrow:
		return 1
	case token.TokenOr:
		return 2
	case token.TokenAnd:
		return 3
	case token.TokenEq, token.TokenNeq, token.TokenStrictEq, token.TokenStrictNeq,
		token.TokenLt, token.TokenGt, token.TokenLte, token.TokenGte:
		return 4
	case token.TokenPlus, token.TokenMinus:
		return 5
	case token.TokenStar, token.TokenSlash, token.TokenPercent:
		return 6
	}
	return 0
}

type span struct{ lo, hi int }

// elements splits a group at its own commas, which is the only place a group is
// allowed to be broken up. The commas are not returned: expand reprints them,
// and never a trailing one — the parser reads a comma as "another element
// follows" and rejects a dangling one.
func (p *printer) elements(open, close int) []span {
	var out []span
	depth := 0
	start := open + 1
	for k := open + 1; k < close; k++ {
		switch {
		case isOpener(p.it[k].kind):
			depth++
		case isCloser(p.it[k].kind):
			depth--
		case p.it[k].kind == token.TokenComma && depth == 0:
			out = append(out, span{start, k})
			start = k + 1
		}
	}
	if start < close {
		out = append(out, span{start, close})
	}
	return out
}

func (p *printer) expand(open, close int, elems []span) {
	base := p.lineIndent
	inner := base + IndentWidth

	p.write(p.it[open].text)
	for idx, el := range elems {
		// A comment written on the same line as the comma before it belongs to
		// the element before the comma, so it stays on that line.
		for el.lo < el.hi && p.it[el.lo].kind == token.TokenComment && p.it[el.lo].line == p.it[el.lo-1].end {
			p.write(" " + p.it[el.lo].text)
			el.lo++
		}
		if el.lo >= el.hi {
			continue
		}
		p.newline(inner)
		// The comma that follows every element but the last shares the line
		// with it, so the element has one column less to work with. Measuring
		// without it puts an element that fits exactly one column over.
		last := idx == len(elems)-1
		if !last {
			p.reserve++
		}
		p.segment(el.lo, el.hi, inner)
		if !last {
			p.reserve--
			p.write(",")
		}
	}
	p.newline(base)
	p.write(p.it[close].text)
}

// cursor is the column the next character will land in. It is not p.col until
// the line's indentation has actually been written, and every fit test is made
// before that — an indent left out of the measurement is a line measured four
// or eight columns short of where it ends up.
func (p *printer) cursor() int {
	if p.needIndent {
		return p.lineIndent
	}
	return p.col
}

func (p *printer) write(s string) {
	if p.needIndent {
		p.buf.WriteString(strings.Repeat(" ", p.lineIndent))
		p.col = p.lineIndent
		p.needIndent = false
	}
	p.buf.WriteString(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		p.col = utf8.RuneCountInString(s[i+1:])
		return
	}
	p.col += utf8.RuneCountInString(s)
}

func (p *printer) newline(indent int) {
	p.buf.WriteByte('\n')
	p.lineIndent = indent
	p.needIndent = true
	p.col = 0
}
