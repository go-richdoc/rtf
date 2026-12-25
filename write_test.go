package rtf

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-richdoc/richdoc"
)

func writeOK(t *testing.T, d *richdoc.Document) string {
	t.Helper()
	// A crash is a failed assertion about the writer, not a process abort that
	// hides which guard was missing.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Write crashed instead of returning: %v", r)
		}
	}()
	b, err := Write(d)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	return string(b)
}

func para(ins ...richdoc.Inline) richdoc.Paragraph { return richdoc.Paragraph{Inlines: ins} }
func txt(s string) richdoc.Text                    { return richdoc.Text{Value: s} }
func doc(bs ...richdoc.Block) *richdoc.Document    { return &richdoc.Document{Blocks: bs} }

func TestEscapeTable(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`a\b`, `a\\b`},
		{`{x}`, `\{x\}`},
		{"caf\u00e9", `caf\u233?`},
		{"\u0393", `\u915?`},
		{"\uf020", `\u-4064?`},
		{"\U0001F600", `\u-10179?\u-8704?`},
		{"a\tb", `a\tab b`},
		{"a\nb", `a\line b`},
		{"a\r\nb", `a\line b`},
		{"a\rb", `a\line b`},
		{"a\u2028b", `a\line b`},
		{"a\u2029b", `a\par b`},
		{"a\x00\x01\x7fb", `ab`},
		{"a\xffb", `a\u-3?b`},
	} {
		var b strings.Builder
		escape(&b, c.in)
		if b.String() != c.want {
			t.Errorf("escape(%q) = %q, want %q", c.in, b.String(), c.want)
		}
	}
}

func TestHostileTextCannotOpenAGroupOrAControlWord(t *testing.T) {
	hostile := `}{\field{\*\fldinst{HYPERLINK "file:///etc/passwd"}}\par\bin9999 }}}`
	d := doc(
		richdoc.Heading{Level: 1, Inlines: []richdoc.Inline{txt(hostile)}},
		para(txt(hostile), richdoc.Code{Value: hostile}, richdoc.Math{TeX: hostile}, richdoc.Image{Alt: hostile}),
		richdoc.CodeBlock{Text: hostile},
		richdoc.MathBlock{TeX: hostile},
		para(richdoc.Anchor{ID: hostile, Inlines: []richdoc.Inline{txt("x")}}),
		para(richdoc.CrossRef{Target: hostile}),
		para(richdoc.Link{URL: "https://x.test/" + hostile, Inlines: []richdoc.Inline{txt("l")}}),
	)
	d.Meta = map[string]string{"title": hostile, "author": hostile, "description": hostile}
	out := writeOK(t, d)
	if strings.Contains(out, "file:///etc") && strings.Contains(out, `\field{\*\fldinst{HYPERLINK "file`) {
		t.Fatalf("hostile text became a field:\n%s", out)
	}
	// Every \bin9999 of the output is the escaped `\\bin9999`, never a control word.
	if all, escaped := strings.Count(out, `\bin9999`), strings.Count(out, `\\bin9999`); all != escaped {
		t.Fatalf("a control word came through: %d of %d are not escaped", all-escaped, all)
	}
	// Every brace and backslash of the hostile text is escaped, so the groups
	// balance: count unescaped braces.
	if o, c := unescapedBraces(out); o != c {
		t.Fatalf("unbalanced groups: %d open, %d close", o, c)
	}
	d2, err := Parse([]byte(out), Limits{})
	if err != nil {
		t.Fatalf("Parse(Write) = %v", err)
	}
	if got := richdoc.PlainText(d2); !strings.Contains(got, hostile) {
		t.Fatalf("round trip lost the hostile text: %q", got)
	}
}

func unescapedBraces(s string) (open, closed int) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '{':
			open++
		case '}':
			closed++
		}
	}
	return
}

func TestNilAndEmptyDocuments(t *testing.T) {
	for _, d := range []*richdoc.Document{nil, {}} {
		out := writeOK(t, d)
		if !strings.HasPrefix(out, `{\rtf1\ansi`) || !strings.HasSuffix(out, "}\n") {
			t.Errorf("skeleton = %q", out)
		}
		if _, err := Parse([]byte(out), Limits{}); err != nil {
			t.Errorf("Parse: %v", err)
		}
	}
}

func TestWriteIsDeterministic(t *testing.T) {
	d := doc(para(txt("a")))
	d.Meta = map[string]string{"title": "T", "author": "A", "description": "D"}
	if writeOK(t, d) != writeOK(t, d) {
		t.Fatal("two writes differ")
	}
	out := writeOK(t, d)
	for _, want := range []string{`{\info{\title T}{\author A}{\doccomm D}}`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestNestedLinksStayReadable(t *testing.T) {
	for _, n := range []int{10, 30, 33, 34, 60, 98, 120} {
		var in richdoc.Inline = txt("x")
		for i := 0; i < n; i++ {
			in = richdoc.Link{URL: "https://a.test/", Inlines: []richdoc.Inline{in}}
		}
		b, err := Write(doc(para(in)))
		if err != nil {
			if !errors.Is(err, ErrLimit) {
				t.Fatalf("%d links: %v", n, err)
			}
			continue
		}
		if _, err := Parse(b, Limits{}); err != nil {
			t.Errorf("%d nested links written, then refused by the reader: %v", n, err)
		}
	}
}

func TestACrossRefTargetCannotBreakTheInstruction(t *testing.T) {
	out := writeOK(t, doc(para(richdoc.CrossRef{Target: "a\nb\u2029c\u2028d", Inlines: []richdoc.Inline{txt("see")}})))
	i := strings.Index(out, "HYPERLINK")
	j := strings.Index(out[i:], "}}")
	if inst := out[i : i+j]; strings.Contains(inst, `\par`) || strings.Contains(inst, `\line`) {
		t.Errorf("a control word in the instruction: %s", inst)
	}
}

func TestAlignmentControlWords(t *testing.T) {
	for class, want := range map[string]string{
		"align-center": `\qc`, "align-right": `\qr`, "align-justify": `\qj`,
	} {
		d := doc(richdoc.Paragraph{Classes: []string{class}, Inlines: []richdoc.Inline{txt("x")}})
		b, err := Write(d)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s: missing %s in %s", class, want, b)
		}
		for _, other := range []string{`\qc`, `\qr`, `\qj`} {
			if other != want && strings.Contains(string(b), other) {
				t.Errorf("%s: unexpected %s in %s", class, other, b)
			}
		}
	}
}

func TestRoundTrip(t *testing.T) {
	d := doc(
		richdoc.Heading{Level: 2, Inlines: []richdoc.Inline{txt("Title \u00e9")}},
		richdoc.Paragraph{Classes: []string{"align-center"}, Inlines: []richdoc.Inline{
			txt("plain "), richdoc.Strong{Inlines: []richdoc.Inline{txt("bold")}},
			txt(" "), richdoc.Emph{Inlines: []richdoc.Inline{txt("ital")}},
			txt(" "), richdoc.Strikethrough{Inlines: []richdoc.Inline{txt("gone")}},
			richdoc.LineBreak{}, txt("next \U0001F600"),
		}},
		richdoc.Paragraph{Classes: []string{"align-right"}, Inlines: []richdoc.Inline{txt("right")}},
		richdoc.Paragraph{Classes: []string{"align-justify"}, Inlines: []richdoc.Inline{txt("just")}},
		para(richdoc.Link{URL: "https://example.test/a", Inlines: []richdoc.Inline{txt("link")}}),
		para(txt("note"), richdoc.Footnote{Blocks: []richdoc.Block{para(txt("the note"))}}),
		richdoc.List{Items: []richdoc.ListItem{
			{Blocks: []richdoc.Block{para(txt("one"))}},
			{Blocks: []richdoc.Block{para(txt("two"))}},
		}},
		richdoc.List{Ordered: true, Start: 3, Items: []richdoc.ListItem{
			{Blocks: []richdoc.Block{para(txt("three"))}},
		}},
		richdoc.Table{
			Header: []richdoc.Cell{{Inlines: []richdoc.Inline{txt("H1")}}, {Inlines: []richdoc.Inline{txt("H2")}}},
			Rows: [][]richdoc.Cell{
				{{Inlines: []richdoc.Inline{txt("a")}}, {Inlines: []richdoc.Inline{txt("b")}}},
				{{Inlines: []richdoc.Inline{txt("c")}, ColSpan: 2}},
			},
		},
	)
	out := writeOK(t, d)
	d2, err := Parse([]byte(out), Limits{})
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, out)
	}
	got := richdoc.PlainText(d2)
	for _, want := range []string{"Title \u00e9", "plain bold ital gone", "next \U0001F600", "right", "just", "link", "note", "the note", "one", "two", "three", "H1", "H2"} {
		if !strings.Contains(got, want) {
			t.Errorf("round trip lost %q:\n%s\n--\n%s", want, got, out)
		}
	}
	if _, ok := d2.Blocks[0].(richdoc.Heading); !ok {
		t.Errorf("first block is %T, want a heading", d2.Blocks[0])
	}
	var tables int
	for _, b := range d2.Blocks {
		if _, ok := b.(richdoc.Table); ok {
			tables++
		}
	}
	if tables != 1 {
		t.Errorf("tables read back: %d\n%s", tables, out)
	}
}

func TestBlocksOfEveryKind(t *testing.T) {
	out := writeOK(t, doc(
		richdoc.BlockQuote{Blocks: []richdoc.Block{para(txt("q"))}},
		richdoc.ThematicBreak{},
		richdoc.RawBlock{Format: "html", Text: "<b>RAW</b>"},
		richdoc.Heading{Level: 99, Inlines: []richdoc.Inline{txt("h")}},
		richdoc.Heading{Level: -1, Inlines: []richdoc.Inline{txt("h0")}},
		richdoc.Paragraph{},
		richdoc.CodeBlock{Text: "x\ny"},
		richdoc.MathBlock{TeX: "a^2"},
		para(richdoc.RawInline{Format: "html", Text: "<i>RAW</i>"}),
	))
	if strings.Contains(out, "RAW") {
		t.Errorf("raw content was written:\n%s", out)
	}
	for _, want := range []string{`\li360`, `\brdrl`, `\brdrb`, `\outlinelvl5`, `\outlinelvl0`, `x\line y`, "a^2"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestLinksPolicy(t *testing.T) {
	for _, c := range []struct {
		url  string
		safe bool
	}{
		{"https://a.test/", true}, {"HTTP://a.test", true}, {"mailto:a@b.test", true},
		{"rel/path", true}, {"#frag", true}, {"/abs", true}, {"?q=1", true},
		{"javascript:alert(1)", false}, {"file:///etc/passwd", false}, {"data:text/html,x", false},
		{"java\tscript:x", false}, {"https://a.test/\x00", false}, {"", false}, {"  ", false},
		{"https://a.test/\x7f", false},
		{`\\evil.example\share\x`, false}, {"//evil.example/share/x", false}, {`/\evil.example/share`, false},
		{"https://a.test/\u2029x", false}, {"https://a.test/\u2028x", false}, {"https://a.test/\u0085x", false},
	} {
		if got := safeLink(c.url); got != c.safe {
			t.Errorf("safeLink(%q) = %v, want %v", c.url, got, c.safe)
		}
	}
	out := writeOK(t, doc(para(
		richdoc.Link{URL: "javascript:alert(1)", Inlines: []richdoc.Inline{txt("bad")}},
		richdoc.Link{URL: `https://a.test/"x" /l`, Inlines: []richdoc.Inline{txt("quoted")}},
		richdoc.CrossRef{Target: `t"1`, Inlines: []richdoc.Inline{txt("see")}},
		richdoc.CrossRef{Target: "t2"},
	)))
	if strings.Contains(out, "javascript") {
		t.Errorf("unsafe link written:\n%s", out)
	}
	for _, want := range []string{`HYPERLINK "https://a.test/%22x%22 /l"`, `HYPERLINK \\l "t%221"`, `HYPERLINK \\l "t2"`, `{\fldrslt{\ul t2}}`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestAnchorsFootnotesAndNestedFootnotes(t *testing.T) {
	out := writeOK(t, doc(para(
		richdoc.Anchor{ID: "id1", Inlines: []richdoc.Inline{txt("anch")}},
		richdoc.Footnote{Blocks: []richdoc.Block{para(txt("outer"), richdoc.Footnote{Blocks: []richdoc.Block{para(txt("inner"))}})}},
	)))
	for _, want := range []string{`{\*\bkmkstart id1}anch{\*\bkmkend id1}`, `{\footnote`, `(inner)`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Count(out, `\footnote`) != 1 {
		t.Errorf("a nested footnote was written as a footnote:\n%s", out)
	}
	// The flag is cleared: a later footnote is a footnote again.
	out = writeOK(t, doc(para(
		richdoc.Footnote{Blocks: []richdoc.Block{para(txt("a"))}},
		richdoc.Footnote{Blocks: []richdoc.Block{para(txt("b"))}},
	)))
	if strings.Count(out, `\footnote`) != 2 {
		t.Errorf("second footnote not written:\n%s", out)
	}
}

func TestListsWithNonParagraphFirstBlock(t *testing.T) {
	out := writeOK(t, doc(
		richdoc.List{Ordered: true, Start: -5, Items: []richdoc.ListItem{
			{Blocks: []richdoc.Block{richdoc.CodeBlock{Text: "c"}, para(txt("after"))}},
			{},
			{Blocks: []richdoc.Block{richdoc.Paragraph{Classes: []string{"align-center"}, Inlines: []richdoc.Inline{txt("mid")}}}},
		}},
		richdoc.List{Items: []richdoc.ListItem{{Blocks: []richdoc.Block{
			para(txt("outer")),
			richdoc.List{Items: []richdoc.ListItem{{Blocks: []richdoc.Block{para(txt("inner"))}}}},
		}}}},
	))
	for _, want := range []string{`1.\tab \par`, `2.\tab \par`, `3.\tab `, `\li720`, `\u8226?\tab outer`, `\qc`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestTableShapes(t *testing.T) {
	cell := func(s string) richdoc.Cell { return richdoc.Cell{Inlines: []richdoc.Inline{txt(s)}} }
	out := writeOK(t, doc(richdoc.Table{
		Caption: []richdoc.Inline{txt("cap")},
		Align:   []richdoc.Alignment{richdoc.AlignCenter, richdoc.AlignRight, richdoc.AlignLeft, richdoc.AlignDefault},
		Header:  []richdoc.Cell{cell("h1"), cell("h2"), cell("h3"), cell("h4")},
		Rows: [][]richdoc.Cell{
			{{Inlines: []richdoc.Inline{txt("rs")}, RowSpan: 3}, {Inlines: []richdoc.Inline{txt("cs")}, ColSpan: 2}, cell("z")},
			{cell("b"), cell("c")}, // short row, under a row span
			{{}, cell("n")},        // empty cell, a nested table
			{cell("only")},
		},
	}))
	for _, want := range []string{`\trhdr`, `\clmgf`, `\clmrg`, `\clvmgf`, `\clvmrg`, `\cellx2250`, `\qc`, `\qr`, `\ql`, `\pard\intbl\cell`, `\row`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if o, c := unescapedBraces(out); o != c {
		t.Errorf("unbalanced: %d %d", o, c)
	}
	if _, err := Parse([]byte(out), Limits{}); err != nil {
		t.Errorf("Parse: %v", err)
	}
}

func TestTableEdgeCases(t *testing.T) {
	cell := func(s string) richdoc.Cell { return richdoc.Cell{Inlines: []richdoc.Inline{txt(s)}} }
	// An empty table writes nothing but the caption.
	out := writeOK(t, doc(richdoc.Table{Caption: []richdoc.Inline{txt("cap")}}))
	if strings.Contains(out, `\trowd`) || !strings.Contains(out, "cap") {
		t.Errorf("empty table:\n%s", out)
	}
	// A row span past the last row is clamped; a column span past the grid too.
	out = writeOK(t, doc(richdoc.Table{Rows: [][]richdoc.Cell{
		{cell("a"), cell("b")},
		{{Inlines: []richdoc.Inline{txt("x")}, ColSpan: 9, RowSpan: 9}},
	}}))
	if strings.Count(out, `\row`) != 2 || strings.Contains(out, `\clvmgf\clmgf\clbrdrt\brdrs\brdrw10\clbrdrl\brdrs\brdrw10\clbrdrb\brdrs\brdrw10\clbrdrr\brdrs\brdrw10\cellx4500\clvmrg`) {
		t.Errorf("clamp:\n%s", out)
	}
	// A cell that spans over a cell a row span still holds stops short of it.
	out = writeOK(t, doc(richdoc.Table{Rows: [][]richdoc.Cell{
		{cell("a"), {Inlines: []richdoc.Inline{txt("rs")}, RowSpan: 2}},
		{{Inlines: []richdoc.Inline{txt("wide")}, ColSpan: 2}},
	}}))
	if strings.Count(out, `\clmgf`) != 0 {
		t.Errorf("a span crossed a covered column:\n%s", out)
	}
	if _, err := Parse([]byte(out), Limits{}); err != nil {
		t.Error(err)
	}
	// A table inside a cell is flattened.
	inner := richdoc.Table{Rows: [][]richdoc.Cell{{cell("deep")}}}
	out = writeOK(t, doc(richdoc.Table{Rows: [][]richdoc.Cell{{
		{Blocks: []richdoc.Block{inner}}, {Blocks: []richdoc.Block{para(txt("p")), richdoc.ThematicBreak{}}},
	}}}))
	if strings.Count(out, `\trowd`) != 1 || !strings.Contains(out, "deep") {
		t.Errorf("nested table:\n%s", out)
	}
	// A cell whose last block is not a paragraph still ends in \cell.
	if strings.Count(out, "\\cell\n") != 2 { // "deep", and the rule that closes the second cell after its paragraph "p"
		t.Errorf("cells:\n%s", out)
	}
}

// A row span covers a column of the rows below it; their own cells must still
// all be written.
func TestRowSpanKeepsEveryCellOfTheRowsBelow(t *testing.T) {
	cell := func(s string) richdoc.Cell { return richdoc.Cell{Inlines: []richdoc.Inline{txt(s)}} }
	rs := func(s string) richdoc.Cell { return richdoc.Cell{Inlines: []richdoc.Inline{txt(s)}, RowSpan: 2} }
	for name, rows := range map[string][][]richdoc.Cell{
		"first": {{rs("AAA")}, {cell("BBB"), cell("CCC")}},
		"mid":   {{rs("HHH"), cell("xxx")}, {cell("DDD"), cell("EEE")}},
	} {
		out := writeOK(t, doc(richdoc.Table{Rows: rows}))
		for _, r := range rows {
			for _, c := range r {
				if want := c.Inlines[0].(richdoc.Text).Value; !strings.Contains(out, want) {
					t.Errorf("%s: %q is missing from\n%s", name, want, out)
				}
			}
		}
	}
}

func TestLimitsAreRefused(t *testing.T) {
	cell := richdoc.Cell{Inlines: []richdoc.Inline{txt("x")}}
	var deepBlocks richdoc.Block = para(txt("x"))
	for i := 0; i < MaxWriteDepth+5; i++ {
		deepBlocks = richdoc.BlockQuote{Blocks: []richdoc.Block{deepBlocks}}
	}
	var deepInline richdoc.Inline = txt("x")
	for i := 0; i < MaxWriteDepth+5; i++ {
		deepInline = richdoc.Strong{Inlines: []richdoc.Inline{deepInline}}
	}
	wide := make([]richdoc.Cell, 0, 3)
	for i := 0; i < 3; i++ {
		wide = append(wide, richdoc.Cell{ColSpan: MaxWriteCols / 2})
	}
	rows := make([][]richdoc.Cell, 1100)
	for i := range rows {
		rows[i] = []richdoc.Cell{{Inlines: cell.Inlines, ColSpan: MaxWriteCols}}
	}
	for name, d := range map[string]*richdoc.Document{
		"deep blocks":   doc(deepBlocks),
		"deep inlines":  doc(para(deepInline)),
		"one huge span": doc(richdoc.Table{Rows: [][]richdoc.Cell{{{ColSpan: MaxWriteCols + 1}}}}),
		"row too wide":  doc(richdoc.Table{Rows: [][]richdoc.Cell{wide}}),
		"cell budget":   doc(richdoc.Table{Rows: rows}),
	} {
		b, err := Write(d)
		if !errors.Is(err, ErrLimit) || b != nil {
			t.Errorf("%s: got %d bytes, err %v; want a refusal wrapping ErrLimit", name, len(b), err)
		}
	}
	// Just inside the bounds is written, and read back by this package.
	var ok richdoc.Block = para(txt("x"))
	for i := 0; i < MaxWriteDepth-2; i++ {
		ok = richdoc.BlockQuote{Blocks: []richdoc.Block{ok}}
	}
	b, err := Write(doc(ok))
	if err != nil {
		t.Fatalf("depth %d refused: %v", MaxWriteDepth, err)
	}
	if _, err := Parse(b, Limits{}); err != nil {
		t.Errorf("the reader refused the deepest written document: %v", err)
	}
	var okIn richdoc.Inline = txt("x")
	for i := 0; i < MaxWriteDepth-2; i++ {
		okIn = richdoc.Emph{Inlines: []richdoc.Inline{okIn}}
	}
	b, err = Write(doc(para(okIn)))
	if err != nil {
		t.Fatalf("inline depth refused: %v", err)
	}
	if _, err := Parse(b, Limits{}); err != nil {
		t.Errorf("the reader refused the deepest inlines: %v", err)
	}
	// Exactly MaxWriteCols wide is fine.
	if _, err := Write(doc(richdoc.Table{Rows: [][]richdoc.Cell{{{ColSpan: MaxWriteCols}}}})); err != nil {
		t.Errorf("a row of exactly %d columns: %v", MaxWriteCols, err)
	}
}

func TestARefusalInsideACellStopsTheTable(t *testing.T) {
	var deep richdoc.Block = para(txt("x"))
	for i := 0; i < MaxWriteDepth+5; i++ {
		deep = richdoc.BlockQuote{Blocks: []richdoc.Block{deep}}
	}
	one := []richdoc.Cell{{Blocks: []richdoc.Block{deep}}}
	b, err := Write(doc(richdoc.Table{Rows: [][]richdoc.Cell{one, one, one}}))
	if !errors.Is(err, ErrLimit) || b != nil {
		t.Fatalf("got %d bytes, err %v", len(b), err)
	}
}

// Only the block guard can refuse a chain that ends in a block with no inlines.
func TestDeepBlocksWithoutInlinesAreRefused(t *testing.T) {
	var deep richdoc.Block = richdoc.CodeBlock{Text: "c"}
	for i := 0; i < MaxWriteDepth+5; i++ {
		deep = richdoc.BlockQuote{Blocks: []richdoc.Block{deep}}
	}
	b, err := Write(doc(deep))
	if !errors.Is(err, ErrLimit) || b != nil {
		t.Fatalf("got %d bytes, err %v", len(b), err)
	}
}

func TestAnEmptyParagraphIsNotWritten(t *testing.T) {
	if out := writeOK(t, doc(richdoc.Paragraph{})); strings.Contains(out, "\\par\n") {
		t.Errorf("an empty paragraph was written:\n%s", out)
	}
	if out := writeOK(t, doc(para(txt("x")))); strings.Count(out, "\\par\n") != 1 {
		t.Errorf("want one paragraph:\n%s", out)
	}
}

func TestACellOfNothingStillEndsInCell(t *testing.T) {
	out := writeOK(t, doc(richdoc.Table{Rows: [][]richdoc.Cell{{
		{Blocks: []richdoc.Block{richdoc.Paragraph{}}},
	}}}))
	if strings.Count(out, "\\pard\\intbl\\cell\n") != 1 {
		t.Errorf("want one empty cell:\n%s", out)
	}
}

// After a refusal the remaining rows are not walked: the work stays flat.
func TestARefusedTableStopsWalkingRows(t *testing.T) {
	var deep richdoc.Block = para(txt("x"))
	for i := 0; i < MaxWriteDepth+5; i++ {
		deep = richdoc.BlockQuote{Blocks: []richdoc.Block{deep}}
	}
	mk := func(n int) *richdoc.Document {
		rows := make([][]richdoc.Cell, n)
		rows[0] = []richdoc.Cell{{Blocks: []richdoc.Block{deep}}}
		for i := 1; i < n; i++ {
			rows[i] = []richdoc.Cell{{Inlines: []richdoc.Inline{txt("y")}}}
		}
		return doc(richdoc.Table{Rows: rows})
	}
	short, long := mk(1), mk(3000)
	a1 := testing.AllocsPerRun(5, func() { _, _ = Write(short) })
	a2 := testing.AllocsPerRun(5, func() { _, _ = Write(long) })
	if a2 > a1+1000 {
		t.Errorf("rows after a refusal were still walked: %v allocs against %v", a2, a1)
	}
}

func TestAlignmentOfAColumnReachesEveryParagraphKind(t *testing.T) {
	out := writeOK(t, doc(richdoc.Table{
		Align: []richdoc.Alignment{richdoc.AlignCenter},
		Rows: [][]richdoc.Cell{{{Blocks: []richdoc.Block{
			richdoc.Heading{Level: 1, Inlines: []richdoc.Inline{txt("h")}},
			richdoc.CodeBlock{Text: "c"},
			para(txt("p")),
		}}}},
	}))
	if strings.Count(out, `\qc`) != 3 {
		t.Errorf("want \\qc on all three paragraphs:\n%s", out)
	}
}

func TestFirstRefusalWins(t *testing.T) {
	w := &writer{out: &strings.Builder{}}
	w.fail("one")
	w.fail("two")
	if !strings.Contains(w.err.Error(), "one") || strings.Contains(w.err.Error(), "two") {
		t.Errorf("err = %v", w.err)
	}
	// After a refusal, blocks and inlines are not walked.
	w.blocks(ctx{}, []richdoc.Block{para(txt("x"))}, 0)
	w.inlines([]richdoc.Inline{txt("x")}, 0)
	w.list(ctx{}, richdoc.List{Items: []richdoc.ListItem{{}, {}}}, 0)
	if w.out.Len() != 0 {
		t.Errorf("wrote after a refusal: %q", w.out.String())
	}
}

func FuzzWrite(f *testing.F) {
	f.Add([]byte(`{\rtf1\ansi{\b bold} text\par}`))
	f.Add([]byte(`{\rtf1\trowd\cellx1000\cellx2000\intbl a\cell b\cell\row}`))
	f.Add([]byte(`{\rtf1 {\field{\*\fldinst{HYPERLINK "https://a.test/"}}{\fldrslt x}}\u915?\par}`))
	f.Fuzz(func(t *testing.T, src []byte) {
		lim := Limits{MaxInput: 1 << 16, MaxNodes: 1 << 12, MaxText: 1 << 18}
		d, err := Parse(src, lim)
		if err != nil {
			return
		}
		out, err := Write(d)
		if err != nil {
			if !errors.Is(err, ErrLimit) {
				t.Fatalf("Write: %v", err)
			}
			return
		}
		if o, c := unescapedBraces(string(out)); o != c {
			t.Fatalf("unbalanced groups %d/%d", o, c)
		}
		if _, err := Parse(out, Limits{}); err != nil {
			t.Fatalf("the reader refused what Write produced: %v\n%s", err, out)
		}
	})
}

// noPanic runs f and reports a panic as a test failure, so a guard whose only
// job is to stop a crash is held by an assertion and not by luck.
func noPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s: the writer crashed instead of returning: %v", what, r)
		}
	}()
	f()
}

func TestATableWithoutColumnsOrWithShortRowsDoesNotCrash(t *testing.T) {
	cell := func(s string) richdoc.Cell { return richdoc.Cell{Inlines: []richdoc.Inline{txt(s)}} }
	// Rows that hold no cell: there is no column to divide the width among.
	noPanic(t, "rows without cells", func() {
		out := writeOK(t, doc(richdoc.Table{Rows: [][]richdoc.Cell{{}, {}}}))
		if strings.Contains(out, `\trowd`) || strings.Contains(out, `\row`) {
			t.Errorf("a grid of no columns wrote a row:\n%s", out)
		}
	})
	// A short row is padded with empty cells, which have no content to walk.
	noPanic(t, "short row", func() {
		out := writeOK(t, doc(richdoc.Table{Rows: [][]richdoc.Cell{
			{cell("a"), cell("b"), cell("c")},
			{cell("d")},
		}}))
		if n := strings.Count(out, "\\pard\\intbl\\cell\n"); n != 2 {
			t.Errorf("want two padding cells, got %d:\n%s", n, out)
		}
		if n := strings.Count(out, `\cellx`); n != 6 {
			t.Errorf("want six cell boundaries, got %d:\n%s", n, out)
		}
	})
}
