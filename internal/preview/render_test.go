package preview

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// A cut escape sequence must not color the rest of the dashboard.
func TestCropANSIDoesNotBleedColor(t *testing.T) {
	line := "\x1b[31m" + strings.Repeat("X", 200)
	got := CropANSI(line, 80)

	if !strings.HasSuffix(got, ansiResetSGR) {
		t.Fatalf("cropped line does not end with a reset: %q", got)
	}
	if n := strings.Count(got, "X"); n != 80 {
		t.Fatalf("visible X count = %d, want 80", n)
	}
}

func TestCropANSICutMidEscapeSequenceDropsIt(t *testing.T) {
	full := "hello\x1b[31mworld"
	cut := full[:strings.IndexByte(full, '\x1b')+3] // "hello" + ESC '[' + '3', no final byte
	got := CropANSI(cut, 80)

	if !strings.HasPrefix(got, "hello") {
		t.Fatalf("cropped output = %q, want it to start with the visible text before the cut sequence", got)
	}
	if !strings.HasSuffix(got, ansiResetSGR) {
		t.Fatalf("cropped output = %q, want a trailing reset even though the only sequence present was incomplete", got)
	}
	if body := strings.TrimSuffix(got, ansiResetSGR); strings.ContainsRune(body, '\x1b') {
		t.Fatalf("a dangling incomplete escape sequence leaked into the output: %q", got)
	}
}

// Ten double-width characters crop to five at a ten-cell width.
func TestCropANSICropsByDisplayCellsNotRunes(t *testing.T) {
	line := strings.Repeat("文", 10)
	if got, want := CropANSI(line, 10), strings.Repeat("文", 5); got != want {
		t.Fatalf("CropANSI(%q, 10) = %q, want %q (5 wide characters = 10 cells)", line, got, want)
	}
}

// linkedBar is the PR bar shape: names, then a hyperlinked number a crop can land inside.
const linkURL = "https://github.com/petersng/bosun/pull/695"

// linkLabel and linkText are linkedBar's cells before and inside its hyperlink.
const linkLabel, linkText = "acme  ", "#695"

var linkedBar = linkLabel + "\x1b]8;;" + linkURL + "\x1b\\" + linkText + "\x1b]8;;\x1b\\" + "  ready"

// OSC ends at BEL or ST, not a CSI final byte, so a CSI-only parser would spill the URL.
func TestCropANSIKeepsAHyperlinkWhole(t *testing.T) {
	got := CropANSI(linkedBar, 20)

	if !strings.Contains(got, "\x1b]8;;"+linkURL+"\x1b\\#695") {
		t.Fatalf("cropped line lost its hyperlink: %q", got)
	}
	if want := CellWidth("acme  #695  ready"); CellWidth(got) != want {
		t.Fatalf("cropped width = %d, want %d: the escapes were measured as text: %q",
			CellWidth(got), want, got)
	}
}

// An SGR reset does not end a link, so every later cell would stay inside it.
func TestCropANSIClosesAnOpenHyperlink(t *testing.T) {
	// Every width from opener to just before closer keeps the opener and drops the closer.
	label := CellWidth(linkLabel)
	checked := 0
	for cols := label + 1; cols <= label+CellWidth(linkText); cols++ {
		got := CropANSI(linkedBar, cols)
		if !strings.Contains(got, "\x1b]8;;"+linkURL) {
			continue // the crop fell before the opener, nothing to close
		}
		checked++
		if !strings.HasSuffix(got, ansiResetHyperlink+ansiResetSGR) {
			t.Errorf("CropANSI(bar, %d) leaves the hyperlink open: %q", cols, got)
		}
	}
	if checked == 0 {
		t.Fatal("no width kept the hyperlink's opener, so nothing was checked")
	}
}

// The hyperlink reset is spent only when a link was opened.
func TestCropANSILeavesUnlinkedLinesAlone(t *testing.T) {
	got := CropANSI("\x1b[31m"+strings.Repeat("X", 200), 80)

	if strings.Contains(got, ansiResetHyperlink) {
		t.Errorf("a line with no hyperlink still paid for one: %q", got)
	}
}

// An unterminated OSC is dropped whole rather than leaving half a URL on screen.
func TestCropANSICutMidHyperlinkDropsIt(t *testing.T) {
	cut := linkedBar[:strings.Index(linkedBar, linkURL)+12] // inside the URL

	got := CropANSI(cut, 80)

	if body := strings.TrimSuffix(got, ansiResetSGR); strings.ContainsRune(body, '\x1b') {
		t.Fatalf("a dangling hyperlink escape leaked into the output: %q", got)
	}
	if !strings.HasPrefix(got, "acme  ") {
		t.Fatalf("cropped output = %q, want it to start with %q", got, "acme  ")
	}
	if strings.Contains(got, "github.com") {
		t.Fatalf("the URL leaked as visible text: %q", got)
	}
}

// An OSC broken by another escape ends there, as on a real terminal.
func TestCropANSIAbortsAMalformedOSC(t *testing.T) {
	got := CropANSI("\x1b]8;;bad\x1b[31mRED TEXT\x1b[0m tail", 40)

	for _, want := range []string{"RED TEXT", "tail"} {
		if !strings.Contains(got, want) {
			t.Errorf("CropANSI swallowed the rest of the line: %q, want it to contain %q", got, want)
		}
	}
	if n, want := CellWidth(got), len("RED TEXT tail"); n != want {
		t.Errorf("visible width = %d, want %d: %q", n, want, got)
	}
	if strings.Contains(got, "bad") {
		t.Errorf("the aborted OSC's own body leaked as text: %q", got)
	}
}

func TestDropCellsSkipsByDisplayCells(t *testing.T) {
	line := strings.Repeat("文", 10)
	if got, want := DropCells(line, 10), strings.Repeat("文", 5); got != want {
		t.Fatalf("DropCells(%q, 10) = %q, want %q", line, got, want)
	}
}

func TestDropCellsKeepsTheStyleOfWhatRemains(t *testing.T) {
	got := DropCells("\x1b[31mabcdef", 3)
	if want := "\x1b[31mdef"; got != want {
		t.Fatalf("DropCells = %q, want %q", got, want)
	}
}

// A split wide rune leaves a space for the cell it still owned.
func TestDropCellsSpacesOutASplitWideRune(t *testing.T) {
	if got, want := DropCells("文文", 1), " 文"; got != want {
		t.Fatalf("DropCells = %q, want %q", got, want)
	}
}

// What CropANSI keeps, padded to the cut, plus what DropCells leaves is as wide as
// the line at every cut.
func TestDropCellsPairsWithCropANSI(t *testing.T) {
	line := "ab\x1b[31m文c\x1b[0m" + linkedBar
	total := CellWidth(line)
	for cut := 0; cut <= total; cut++ {
		head := PadCells(CropANSI(line, cut), cut)
		if got := CellWidth(head) + CellWidth(DropCells(line, cut)); got != total {
			t.Errorf("cut at %d: halves measure %d cells, want the line's %d", cut, got, total)
		}
	}
}

// A CRLF line's trailing CR goes even under git's whitespace highlight, other escapes
// go, and other control bytes show in caret notation.
func TestKeepSGRLeavesOnlyColorAndText(t *testing.T) {
	for _, c := range []struct{ name, line, want string }{
		{"a colored CRLF line", "\x1b[32m+foo\x1b[m\x1b[41m\r\x1b[m", "\x1b[32m+foo\x1b[m\x1b[41m\x1b[m"},
		{"a plain CRLF line", "+foo\r", "+foo"},
		{"cursor motion", "+a\x1b[2Ab\x1b[10;5Hc", "+abc"},
		{"a carriage return mid-line", "+a\rb", "+a^Mb"},
		{"a lone escape", "+a\x1b", "+a^["},
		{"other controls", "+\x07\x08\x7f\tx", "+^G^H^?\tx"},
		{"a screen reset and an OSC title", "+\x1bc\x1b]0;title\x07x", "+x"},
		{"a private CSI ending in m", "+\x1b[>4;1mx\x1b[1;31my", "+x\x1b[1;31my"},
	} {
		if got := KeepSGR(c.line); got != c.want {
			t.Errorf("%s: KeepSGR(%q) = %q, want %q", c.name, c.line, got, c.want)
		}
	}
}

// fitCellsCases stress every CropANSI and PadCells branch: edge escapes, wide and
// zero-width runes, controls and invalid UTF-8.
var fitCellsCases = []string{
	"",
	"plain ascii text",
	"\x1b[31m" + strings.Repeat("X", 200),
	"hello\x1b[3",
	"\x1b[38;2;215;119;87m\u256d\u2500\u2500\x1b[0m \x1b[1mClaude\x1b[22m \u2500\u256e",
	"\u4f60\u597d\u4e16\u754c wide \U0001F600 emoji \U0001F468\u200d\U0001F469",
	"e\u0301 combining \u200b zero \u00ad soft",
	"tab\there\x01ctl\x7fdel\u0085c1",
	"bad \xff\xfe utf8 \xed\xa0\x80 surrogate \xc3",
	"\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\ after",
	"\x1b]8;;https://example.com\alink never closed",
	"\x1b]0;title\x01aborted OSC",
	"\x1b]8;;https://example.com\x1b[31mabort by ESC",
	"lone escape at end\x1b",
	"\x1b\x1b[31mdouble escape",
	"\x1b\u00e9 escape before a multibyte rune",
	"\x1bc\x1b7two byte escapes\x1b8",
	"ab\u4f60\x1b[32mcd",
	"\x1b[m\x1b[m\x1b[m",
	strings.Repeat("\u4f60", 100),
	strings.Repeat("a\u4f60", 70) + "\x1b[0m",
}

// assertFitCellsMatches compares FitCells with crop then pad at every width up to past line's own.
func assertFitCellsMatches(t *testing.T, line string) {
	t.Helper()
	for cols := -1; cols <= CellWidth(line)+3; cols++ {
		want := PadCells(CropANSI(line, cols), cols)
		if got := FitCells(line, cols); got != want {
			t.Fatalf("FitCells(%q, %d) = %q, want %q", line, cols, got, want)
		}
	}
}

// FitCells matches crop then pad on hand-picked edge cases and on random lines built from
// the same pieces.
func TestFitCellsMatchesCropThenPad(t *testing.T) {
	for _, line := range fitCellsCases {
		assertFitCellsMatches(t, line)
	}
	pieces := []string{
		"a", "Z", " ", "~", "\t", "\x00", "\x1b", "\x07", "\\", "[", "]", "m", ";",
		"\x1b[", "\x1b]", "\x1b]8;;", "\x1b[1;38;2;1;2;3m", "\x1b[0m", "\x1b]8;;u\x07", "\x1b]8;;\x1b\\",
		"\u4f60", "\U0001F600", "\u0301", "\u200d", "\u2500", "\u00e9", "\xff", "\xc3", "\xe4\xbd",
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		var b strings.Builder
		for range rng.IntN(30) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		assertFitCellsMatches(t, b.String())
	}
}

// FuzzFitCells checks FitCells matches crop then pad and is exactly cols wide.
func FuzzFitCells(f *testing.F) {
	for _, line := range fitCellsCases {
		f.Add(line, 10)
		f.Add(line, 80)
	}
	f.Fuzz(func(t *testing.T, line string, cols int) {
		cols %= 300
		want := PadCells(CropANSI(line, cols), cols)
		got := FitCells(line, cols)
		if got != want {
			t.Fatalf("FitCells(%q, %d) = %q, want %q", line, cols, got, want)
		}
		if cols > 0 && CellWidth(got) != cols {
			t.Fatalf("FitCells(%q, %d) is %d cells wide", line, cols, CellWidth(got))
		}
	})
}
