// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package rtf

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/go-richdoc/richdoc"
)

// What [Write] refuses. Every one wraps [ErrLimit], and no bytes are returned:
// a writer that quietly cut the document short would hand back a file that
// looks complete and is not.
const (
	// MaxWriteDepth is how deeply blocks and inlines may nest in a document
	// handed to [Write]. Every level of inline formatting opens one RTF group,
	// and the reader in this package refuses groups nested past 256, so a file
	// this writer produced is a file this package can read.
	MaxWriteDepth = 100

	// MaxWriteCols is the most columns one table may have, spans counted.
	MaxWriteCols = 1024

	// MaxWriteCells is the most table cells one document may write, counting
	// the empty cells that a span adds. A cell that spans 1024 columns costs one
	// cell in the model and 1024 in the file, so without this bound a few
	// hundred bytes of input could ask for gigabytes of output.
	MaxWriteCells = 1 << 20
)

// Write renders a [richdoc.Document] as an RTF 1.9.1 document.
//
// # What is written
//
// A header (fonts, the Unicode byte count), the document's title and author in
// an \info group, then the body: headings, paragraphs with their alignment,
// bullet and numbered lists, block quotes, code, tables with spans and a header
// row, hyperlinks as HYPERLINK fields, footnotes and bookmarks. Bold, italic and
// strike are groups; code is Courier New.
//
// # Escaping
//
// Per the RTF 1.9.1 specification, "As previously mentioned, the backslash (\)
// and braces ({ }) have special meaning in RTF. To use these characters as
// text, precede them with a backslash, as in the control symbols \\, \{, and
// \}" (page 10). Everything outside printable ASCII is written as \uN followed
// by a "?" fallback: N is the UTF-16 code unit "expressed as signed 16-bit
// numbers", so U+F020 is \u-4064, and a character above U+FFFF is its surrogate
// pair, two \uN (page 15). The header states \uc1, so the reader skips exactly
// the one "?" after each. A tab is \tab and a line break \line; any other
// control character is dropped, since RTF has no spelling for it.
//
// A text can therefore never open a group, close one or start a control word,
// whatever it holds. There is no other way for document text to reach the
// output: every string the model carries goes through one function.
//
// # What is not written
//
//   - A link whose scheme is not http, https or mailto, and is not relative
//     or a #fragment, is written as its text. Word follows a HYPERLINK field
//     when the user clicks, and a document that came from a PDF or a mail is
//     not trusted to name file: or javascript: targets.
//   - Pictures: the model carries a URL, and RTF carries bytes. The alt text is
//     written in their place.
//   - RawBlock and RawInline are dropped, which is what the model says a
//     converter may do with a format it cannot render; maths is written as its
//     TeX source in code font.
//   - A footnote inside a footnote is written as its text, in parentheses,
//     because Word has no footnote within a footnote.
//   - A nested table is flattened into the cell that holds it, as the reader
//     in this package does.
//
// Write is deterministic. A nil document is an empty page and no error. The
// error is non-nil only for a document past a bound: it wraps [ErrLimit].
func Write(d *richdoc.Document) ([]byte, error) {
	w := &writer{out: &strings.Builder{}}
	w.out.WriteString("{\\rtf1\\ansi\\ansicpg1252\\uc1\\deff0\n")
	w.out.WriteString("{\\fonttbl{\\f0\\froman\\fcharset0 Times New Roman;}{\\f1\\fmodern\\fcharset0 Courier New;}}\n")
	if d != nil {
		w.info(d)
	}
	w.out.WriteString("\\deflang1033\\widowctrl\n")
	if d != nil {
		w.blocks(ctx{}, d.Blocks, 0)
	}
	if w.err != nil {
		return nil, w.err
	}
	w.out.WriteString("}\n")
	return []byte(w.out.String()), nil
}

// ctx is what a block inherits from the blocks around it.
type ctx struct {
	indent int    // nesting, in units of 360 twips (a quarter inch)
	intbl  bool   // inside a table cell
	align  string // "\qc", "\qr", "\qj" or ""
	quote  bool   // inside a block quote
}

type writer struct {
	out       *strings.Builder
	err       error
	cells     int
	footnoted bool // inside a footnote body
}

// fail records the first refusal; everything after it is a no-op.
func (w *writer) fail(format string, args ...any) {
	if w.err == nil {
		w.err = fmt.Errorf("rtf: write: "+format+": %w", append(args, ErrLimit)...)
	}
}

// info writes the document's own words about itself: the \info group.
func (w *writer) info(d *richdoc.Document) {
	var b strings.Builder
	for _, k := range [...]struct{ key, word string }{
		{"title", "title"}, {"author", "author"}, {"description", "doccomm"},
	} {
		if v := d.Meta[k.key]; v != "" {
			b.WriteString("{\\" + k.word + " ")
			escape(&b, v)
			b.WriteString("}")
		}
	}
	if b.Len() > 0 {
		w.out.WriteString("{\\info" + b.String() + "}\n")
	}
}

func (w *writer) blocks(c ctx, bs []richdoc.Block, depth int) {
	for _, b := range bs {
		if w.err != nil {
			return
		}
		w.block(c, b, depth+1)
	}
}

// headingSize is a heading's font size in half-points, by level.
var headingSize = [...]int{40, 32, 28, 26, 24, 22}

func (w *writer) block(c ctx, b richdoc.Block, depth int) {
	if depth > MaxWriteDepth {
		w.fail("nesting deeper than %d", MaxWriteDepth)
		return
	}
	switch n := b.(type) {
	case richdoc.Heading:
		level := min(max(n.Level, 1), 6)
		w.para(c, fmt.Sprintf("\\outlinelvl%d\\keepn\\sb240\\sa120\\b\\fs%d", level-1, headingSize[level-1]), "", n.Inlines, depth)
	case richdoc.Paragraph:
		w.para(c, "\\sa120"+alignOf(n.Classes, c.align), "", n.Inlines, depth)
	case richdoc.List:
		w.list(c, n, depth)
	case richdoc.CodeBlock:
		var b strings.Builder
		escape(&b, n.Text)
		w.open(c, "\\sa120\\f1\\fs20")
		w.out.WriteString(b.String() + "\\par\n")
	case richdoc.BlockQuote:
		q := c
		q.indent++
		q.quote = true
		w.blocks(q, n.Blocks, depth)
	case richdoc.Table:
		w.table(c, n, depth)
	case richdoc.ThematicBreak:
		w.open(c, "\\sa120\\brdrb\\brdrs\\brdrw10\\brsp20")
		w.out.WriteString("\\par\n")
	case richdoc.MathBlock:
		var b strings.Builder
		escape(&b, n.TeX)
		w.open(c, "\\sa120\\f1\\fs20")
		w.out.WriteString(b.String() + "\\par\n")
	}
	// RawBlock, and any block a later richdoc adds: nothing. The set is closed
	// and unexported, so no test outside richdoc can build a foreign block; the
	// test that holds one of every kind is where an addition gets noticed.
}

// open starts a paragraph: \pard, its place, then the properties asked for, then
// \plain's counterpart for the characters.
func (w *writer) open(c ctx, props string) {
	w.out.WriteString("\\pard\\plain")
	if c.intbl {
		w.out.WriteString("\\intbl")
	}
	if c.indent > 0 {
		w.out.WriteString("\\li" + strconv.Itoa(c.indent*360))
	}
	if c.quote {
		w.out.WriteString("\\brdrl\\brdrs\\brdrw10\\brsp100")
	}
	if c.align != "" && !strings.Contains(props, "\\q") {
		w.out.WriteString(c.align)
	}
	w.out.WriteString(props)
	if !strings.Contains(props, "\\f1") {
		w.out.WriteString("\\f0")
	}
	if !strings.Contains(props, "\\fs") {
		w.out.WriteString("\\fs24")
	}
	w.out.WriteByte(' ')
}

// para writes one paragraph of inlines, with an optional list marker. A
// paragraph of nothing is not written.
func (w *writer) para(c ctx, props, marker string, ins []richdoc.Inline, depth int) {
	if len(ins) == 0 && marker == "" {
		return
	}
	w.open(c, props)
	if marker != "" {
		w.out.WriteString(marker)
	}
	w.inlines(ins, depth)
	w.out.WriteString("\\par\n")
}

// alignOf is the paragraph alignment a class carries: the reader in this package
// maps \qc, \qr and \qj to align-center, align-right and align-justify.
func alignOf(classes []string, inherited string) string {
	for _, c := range classes {
		switch c {
		case "align-center":
			return "\\qc"
		case "align-right":
			return "\\qr"
		case "align-justify":
			return "\\qj"
		}
	}
	return inherited
}

func (w *writer) list(c ctx, l richdoc.List, depth int) {
	n := l.Start
	if n < 1 {
		n = 1
	}
	for _, item := range l.Items {
		if w.err != nil {
			return
		}
		marker := "\\u8226?\\tab "
		if l.Ordered {
			marker = strconv.Itoa(n) + ".\\tab "
			n++
		}
		in := c
		in.indent++
		rest := item.Blocks
		first := "\\sa60\\fi-360"
		if len(rest) > 0 {
			if p, ok := rest[0].(richdoc.Paragraph); ok {
				// The marker opens the item's own first paragraph.
				w.para(in, first+alignOf(p.Classes, in.align), marker, p.Inlines, depth+1)
				rest = rest[1:]
				marker = ""
			}
		}
		if marker != "" {
			// The item opens with something that is not a paragraph: the marker
			// stands alone, and the blocks follow it.
			w.para(in, first, marker, nil, depth+1)
		}
		w.blocks(in, rest, depth+1)
	}
}

func (w *writer) inlines(ins []richdoc.Inline, depth int) {
	for _, in := range ins {
		if w.err != nil {
			return
		}
		w.inline(in, depth+1)
	}
}

// group writes "{\<word> " around what f writes.
func (w *writer) group(word string, depth int, f func()) {
	w.out.WriteString("{" + word + " ")
	f()
	w.out.WriteString("}")
}

func (w *writer) inline(in richdoc.Inline, depth int) {
	if depth > MaxWriteDepth {
		w.fail("nesting deeper than %d", MaxWriteDepth)
		return
	}
	switch n := in.(type) {
	case richdoc.Text:
		escape(w.out, n.Value)
	case richdoc.Emph:
		w.group("\\i", depth, func() { w.inlines(n.Inlines, depth) })
	case richdoc.Strong:
		w.group("\\b", depth, func() { w.inlines(n.Inlines, depth) })
	case richdoc.Strikethrough:
		w.group("\\strike", depth, func() { w.inlines(n.Inlines, depth) })
	case richdoc.Code:
		w.group("\\f1", depth, func() { escape(w.out, n.Value) })
	case richdoc.Math:
		w.group("\\f1", depth, func() { escape(w.out, n.TeX) })
	case richdoc.LineBreak:
		w.out.WriteString("\\line ")
	case richdoc.Link:
		if !safeLink(n.URL) {
			w.inlines(n.Inlines, depth)
			return
		}
		w.field(n.URL, "", n.Inlines, depth)
	case richdoc.Image:
		escape(w.out, n.Alt)
	case richdoc.Footnote:
		w.footnote(n, depth)
	case richdoc.Anchor:
		w.out.WriteString("{\\*\\bkmkstart ")
		escape(w.out, n.ID)
		w.out.WriteString("}")
		w.inlines(n.Inlines, depth)
		w.out.WriteString("{\\*\\bkmkend ")
		escape(w.out, n.ID)
		w.out.WriteString("}")
	case richdoc.CrossRef:
		if len(n.Inlines) == 0 {
			n.Inlines = []richdoc.Inline{richdoc.Text{Value: n.Target}}
		}
		w.field("", n.Target, n.Inlines, depth)
	}
	// RawInline: nothing, as RawBlock above.
}

// field writes a HYPERLINK field: to a URL, or with \l to a bookmark.
//
// The instruction is text between quotes, so a quote in the target would end it
// early and let the rest of the target be read as switches. It is written as
// %22, which is also what a URL would carry.
func (w *writer) field(url, bookmark string, ins []richdoc.Inline, depth int) {
	w.out.WriteString("{\\field{\\*\\fldinst{HYPERLINK ")
	if bookmark != "" {
		w.out.WriteString("\\\\l ")
		url = bookmark
	}
	w.out.WriteString("\"")
	escape(w.out, strings.ReplaceAll(strings.NewReplacer("\u2028", " ", "\u2029", " ", "\n", " ", "\r", " ", "\t", " ").Replace(url), "\"", "%22"))
	w.out.WriteString("\"}}{\\fldrslt{\\ul ")
	// A field opens three groups, so it costs three levels of the bound.
	w.inlines(ins, depth+2)
	w.out.WriteString("}}}")
}

func (w *writer) footnote(n richdoc.Footnote, depth int) {
	// depth is bounded by the inline walk that called this.
	if w.footnoted {
		w.out.WriteString("(")
		escape(w.out, strings.TrimSpace(richdoc.PlainText(&richdoc.Document{Blocks: n.Blocks})))
		w.out.WriteString(")")
		return
	}
	w.out.WriteString("{\\super\\chftn}{\\footnote\\pard\\plain\\fs20 {\\super\\chftn} ")
	w.footnoted = true
	w.blocks(ctx{}, n.Blocks, depth)
	w.footnoted = false
	w.out.WriteString("}")
}

// safeLink says whether a URL may become a HYPERLINK: http, https, mailto, a
// relative reference or a #fragment, with no control character anywhere (a
// browser or Word strips a tab from "java\tscript:").
func safeLink(u string) bool {
	u = strings.TrimSpace(u)
	for _, r := range u {
		if r < 0x20 || r == 0x7f {
			return false
		}
		if (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || r == '\\' {
			return false
		}
	}
	if u == "" {
		return false
	}
	// "//host/share" is a UNC path to Word, which would open it (and send
	// credentials): file: access by another spelling.
	if strings.HasPrefix(u, "//") {
		return false
	}
	i := strings.IndexAny(u, ":/?#")
	if i < 0 || u[i] != ':' {
		return true // relative, or a fragment
	}
	switch strings.ToLower(u[:i]) {
	case "http", "https", "mailto":
		return true
	}
	return false
}

// escape writes s as RTF text. It is the ONLY way a string of the document
// reaches the output.
func escape(b *strings.Builder, s string) {
	prevCR := false
	for _, r := range s {
		cr := r == '\r'
		switch {
		case r == '\n' && prevCR:
			// The second half of a CRLF, already written as one line break.
		case r == '\\' || r == '{' || r == '}':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString("\\tab ")
		case r == '\n' || cr || r == 0x2028:
			b.WriteString("\\line ")
		case r == 0x2029:
			b.WriteString("\\par ")
		case r < 0x20 || r == 0x7f:
			// No spelling in RTF; dropped.
		case r < 0x7f:
			b.WriteRune(r)
		case r <= 0xFFFF:
			b.WriteString("\\u" + strconv.Itoa(int(int16(r))) + "?")
		default:
			hi, lo := utf16.EncodeRune(r)
			b.WriteString("\\u" + strconv.Itoa(int(int16(hi))) + "?\\u" + strconv.Itoa(int(int16(lo))) + "?")
		}
		prevCR = cr
	}
}

// table writes a table. Inside a cell it is flattened into paragraphs.
func (w *writer) table(c ctx, t richdoc.Table, depth int) {
	if len(t.Caption) > 0 {
		w.para(c, "\\sa60\\i", "", t.Caption, depth)
	}
	var rows [][]richdoc.Cell
	if len(t.Header) > 0 {
		rows = append(rows, t.Header)
	}
	rows = append(rows, t.Rows...)
	if c.intbl {
		for _, r := range rows {
			for _, cell := range r {
				w.blocks(c, cell.Content(), depth)
			}
		}
		return
	}
	ncols := 0
	// Columns a row-spanning cell from above still covers count toward the
	// width of the rows below it, or their last cells would be cut off.
	var covers []struct{ rows, span int }
	for ri, r := range rows {
		n := 0
		kept := covers[:0]
		for _, cv := range covers {
			n += cv.span
			if cv.rows--; cv.rows > 0 {
				kept = append(kept, cv)
			}
		}
		covers = kept
		for _, cell := range r {
			span := max(cell.ColSpan, 1)
			if span > MaxWriteCols || n+span > MaxWriteCols {
				w.fail("a table row wider than %d columns", MaxWriteCols)
				return
			}
			n += span
			if rs := min(max(cell.RowSpan, 1), len(rows)-ri); rs > 1 {
				covers = append(covers, struct{ rows, span int }{rs - 1, span})
			}
		}
		ncols = max(ncols, n)
	}
	if ncols == 0 {
		return
	}
	// Per column, what a row-spanning cell above still covers.
	type cover struct {
		rows  int
		hflag string
	}
	pending := make([]cover, ncols)
	width := 9000 / max(ncols, 1)
	for ri, r := range rows {
		if w.err != nil {
			return
		}
		type slot struct {
			flags string
			cell  *richdoc.Cell
		}
		slots := make([]slot, 0, ncols)
		ci := 0
		for pos := 0; pos < ncols; {
			if pending[pos].rows > 0 {
				slots = append(slots, slot{flags: "\\clvmrg" + pending[pos].hflag})
				pending[pos].rows--
				pos++
				continue
			}
			if ci >= len(r) {
				slots = append(slots, slot{})
				pos++
				continue
			}
			cell := &r[ci]
			ci++
			span := min(max(cell.ColSpan, 1), ncols-pos)
			for k := 1; k < span; k++ {
				if pending[pos+k].rows > 0 { // hostile overlap: stop at it
					span = k
					break
				}
			}
			rs := min(max(cell.RowSpan, 1), len(rows)-ri)
			for k := 0; k < span; k++ {
				h := ""
				switch {
				case span > 1 && k == 0:
					h = "\\clmgf"
				case span > 1:
					h = "\\clmrg"
				}
				v := ""
				if rs > 1 {
					v = "\\clvmgf"
					pending[pos+k] = cover{rows: rs - 1, hflag: h}
				}
				s := slot{flags: v + h}
				if k == 0 {
					s.cell = cell
				}
				slots = append(slots, s)
			}
			pos += span
		}
		w.cells += len(slots)
		if w.cells > MaxWriteCells {
			w.fail("more than %d table cells", MaxWriteCells)
			return
		}
		w.out.WriteString("\\trowd\\trgaph108\\trleft0")
		if ri == 0 && len(t.Header) > 0 {
			w.out.WriteString("\\trhdr")
		}
		for i, s := range slots {
			w.out.WriteString(s.flags + "\\clbrdrt\\brdrs\\brdrw10\\clbrdrl\\brdrs\\brdrw10\\clbrdrb\\brdrs\\brdrw10\\clbrdrr\\brdrs\\brdrw10")
			w.out.WriteString("\\cellx" + strconv.Itoa((i+1)*width))
		}
		w.out.WriteByte('\n')
		for i, s := range slots {
			cc := ctx{intbl: true, quote: false}
			if i < len(t.Align) {
				switch t.Align[i] {
				case richdoc.AlignCenter:
					cc.align = "\\qc"
				case richdoc.AlignRight:
					cc.align = "\\qr"
				case richdoc.AlignLeft:
					cc.align = "\\ql"
				}
			}
			w.cellContent(cc, s.cell, depth)
		}
		w.out.WriteString("\\row\n")
	}
}

// cellContent writes the blocks of one cell, the last of which ends in \cell
// where it would end in \par.
func (w *writer) cellContent(c ctx, cell *richdoc.Cell, depth int) {
	if cell == nil {
		w.out.WriteString("\\pard\\intbl\\cell\n")
		return
	}
	outer := w.out
	w.out = &strings.Builder{}
	w.blocks(c, cell.Content(), depth)
	body := w.out.String()
	w.out = outer
	body, ok := strings.CutSuffix(body, "\\par\n")
	if !ok {
		w.out.WriteString("\\pard\\intbl\\cell\n")
		return
	}
	w.out.WriteString(body + "\\cell\n")
}
