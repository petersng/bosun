package preview

import (
	"strings"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
)

// ansiEsc begins every escape sequence CropANSI handles.
const ansiEsc = 0x1b

// CropANSI truncates line to at most cols display cells, dropping a cut escape sequence
// and ending with a reset. ansi.Truncate emits no reset, so colors would bleed, and it
// measures grapheme clusters where PadCells measures runes.
func CropANSI(line string, cols int) string {
	if cols <= 0 {
		return ""
	}
	var b strings.Builder
	width := 0
	var esc cropEscapes
	for i := 0; i < len(line); {
		if width >= cols {
			break
		}
		if line[i] == ansiEsc {
			i = esc.write(&b, line, i)
			continue
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		w := runewidth.RuneWidth(r)
		if width+w > cols {
			break
		}
		b.WriteRune(r)
		width += w
		i += size
	}
	esc.close(&b)
	return b.String()
}

// cropEscapes tracks escape sequences a crop copied, so it can close what they left open.
type cropEscapes struct {
	seen, linkOpen bool
}

// write copies the escape sequence at line[i] to b, dropping a truncated one, and
// returns the index past it.
func (e *cropEscapes) write(b *strings.Builder, line string, i int) int {
	end, complete := ansiSeqEnd(line, i)
	e.seen = true
	if complete {
		b.WriteString(line[i:end])
		if opens, ok := hyperlinkOpens(line[i:end]); ok {
			e.linkOpen = opens
		}
	}
	return end
}

// close ends an open hyperlink, which an SGR reset does not, then resets SGR.
func (e cropEscapes) close(b *strings.Builder) {
	if e.linkOpen {
		b.WriteString(ansiResetHyperlink)
	}
	if e.seen {
		b.WriteString(ansiResetSGR)
	}
}

// padSpaces is written in chunks by FitCells, so padding never allocates.
const padSpaces = "                                                                "

// FitCells crops line to cols cells and pads it to exactly cols in one pass, byte for
// byte PadCells(CropANSI(line, cols), cols). Printable ASCII runs are copied whole.
func FitCells(line string, cols int) string {
	if cols <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(line) + cols + len(ansiResetHyperlink) + len(ansiResetSGR))
	width := 0
	var esc cropEscapes
	// Box drawing and rules repeat one rune, so its width is looked up once.
	lastRune, lastWidth := rune(-1), 0
	for i := 0; i < len(line) && width < cols; {
		c := line[i]
		if c >= 0x20 && c <= 0x7e {
			end := min(i+cols-width, len(line))
			j := i + 1
			for j < end && line[j] >= 0x20 && line[j] <= 0x7e {
				j++
			}
			b.WriteString(line[i:j])
			width += j - i
			i = j
			continue
		}
		if c == ansiEsc {
			i = esc.write(&b, line, i)
			continue
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		if r != lastRune {
			lastRune, lastWidth = r, runewidth.RuneWidth(r)
		}
		w := lastWidth
		if width+w > cols {
			break
		}
		if r == utf8.RuneError && size == 1 {
			b.WriteRune(r)
		} else {
			b.WriteString(line[i : i+size])
		}
		width += w
		i += size
	}
	esc.close(&b)
	for pad := cols - width; pad > 0; pad -= len(padSpaces) {
		b.WriteString(padSpaces[:min(pad, len(padSpaces))])
	}
	return b.String()
}

// DropCells removes line's first cols display cells, measured as CropANSI and PadCells
// do. Escape sequences passed over are kept, so the rest keeps its color and hyperlink,
// and a split wide rune leaves spaces for its remaining cells.
func DropCells(line string, cols int) string {
	if cols <= 0 {
		return line
	}
	var b strings.Builder
	width := 0
	for i := 0; i < len(line); {
		if line[i] == ansiEsc {
			end, complete := ansiSeqEnd(line, i)
			if complete {
				b.WriteString(line[i:end])
			}
			i = end
			continue
		}
		if width >= cols {
			b.WriteString(line[i:])
			break
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		width += runewidth.RuneWidth(r)
		i += size
		if width > cols {
			b.WriteString(strings.Repeat(" ", width-cols))
		}
	}
	return b.String()
}

// hyperlinkOpens reports whether seq is an OSC 8 hyperlink and whether it opens one
// (a URI is present) or closes one.
func hyperlinkOpens(seq string) (opens, isLink bool) {
	body, ok := strings.CutPrefix(seq, "\x1b]8;")
	if !ok {
		return false, false
	}
	// "<params>;<uri>" plus terminator remains; an empty URI is the closer.
	body = strings.TrimSuffix(strings.TrimSuffix(body, "\x1b\\"), "\a")
	_, uri, ok := strings.Cut(body, ";")
	return ok && uri != "", true
}

// ansiSeqEnd finds where the escape sequence at i ends: a CSI in full, an OSC (which
// carries hyperlinks) through its terminator, else two bytes. complete is false when
// the string ends first.
func ansiSeqEnd(line string, i int) (end int, complete bool) {
	n := len(line)
	if i+1 >= n {
		return n, false
	}
	switch line[i+1] {
	case '[':
		for j := i + 2; j < n; j++ {
			if c := line[j]; c >= 0x40 && c <= 0x7e {
				return j + 1, true
			}
		}
	case ']':
		// An OSC ends at BEL or ST (ESC \). Any other control byte aborts it, as on a real
		// terminal, and reports incomplete so the caller drops just the partial sequence.
		for j := i + 2; j < n; j++ {
			switch {
			case line[j] == 0x07:
				return j + 1, true
			case line[j] == ansiEsc:
				if j+1 < n && line[j+1] == '\\' {
					return j + 2, true
				}
				return j, false
			case line[j] < 0x20:
				return j, false
			}
		}
	default:
		return i + 2, true
	}
	return n, false
}

// KeepSGR makes line safe to draw as text: SGR sequences are kept, other escapes
// dropped, a CR followed only by SGR dropped (CRLF files), and other control bytes but
// tab shown in caret notation.
func KeepSGR(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		c := line[i]
		switch {
		case c == ansiEsc && i+1 < len(line):
			end, complete := ansiSeqEnd(line, i)
			if complete && isSGR(line[i:end]) {
				b.WriteString(line[i:end])
			}
			i = end
			continue
		case c == '\r' && onlySGR(line[i+1:]):
		case c == '\t':
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			b.WriteString("^" + string(rune(c^0x40)))
		default:
			b.WriteByte(c)
		}
		i++
	}
	return b.String()
}

// isSGR reports whether seq is CSI, digits, ; and :, then m. A private CSI ending in m,
// such as xterm's CSI > 4 m, is not SGR.
func isSGR(seq string) bool {
	params, ok := strings.CutPrefix(seq, "\x1b[")
	if !ok || !strings.HasSuffix(params, "m") {
		return false
	}
	return strings.Trim(params[:len(params)-1], "0123456789;:") == ""
}

// onlySGR reports whether rest holds nothing but whole SGR sequences.
func onlySGR(rest string) bool {
	for i := 0; i < len(rest); {
		if rest[i] != ansiEsc {
			return false
		}
		end, complete := ansiSeqEnd(rest, i)
		if !complete || !isSGR(rest[i:end]) {
			return false
		}
		i = end
	}
	return true
}

// CellWidth measures line's display width as CropANSI crops it: escapes cost nothing,
// everything else its rune width.
func CellWidth(line string) int {
	width := 0
	for i := 0; i < len(line); {
		if line[i] == ansiEsc {
			end, _ := ansiSeqEnd(line, i)
			i = end
			continue
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		width += runewidth.RuneWidth(r)
		i += size
	}
	return width
}

// PadCells right-pads s with spaces to cols display cells. Paired with CropANSI, every
// line ends up exactly cols wide.
func PadCells(s string, cols int) string {
	if cols <= 0 {
		return s
	}
	if w := CellWidth(s); w < cols {
		return s + strings.Repeat(" ", cols-w)
	}
	return s
}

// WindowEndingAtCursor crops a frame to rows lines ending at the lower of the cursor
// row and the last non-blank row, so content below a mid-screen cursor is kept.
func WindowEndingAtCursor(f Frame, rows int) []string {
	lines := f.Lines
	if rows <= 0 || len(lines) <= rows {
		return lines
	}

	end := max(f.CursorRow, lastNonBlankLine(lines))
	stop := min(max(end-rows+1, 0)+rows, len(lines))
	return lines[stop-rows : stop]
}

// lastNonBlankLine returns the index of the last line not entirely spaces ignoring
// escapes, or 0 when all are blank.
func lastNonBlankLine(lines []string) int {
	for i := len(lines) - 1; i > 0; i-- {
		if !lineIsBlank(lines[i]) {
			return i
		}
	}
	return 0
}

// lineIsBlank reports whether line is entirely spaces or empty, ignoring escapes.
func lineIsBlank(line string) bool {
	for i := 0; i < len(line); {
		if line[i] == ansiEsc {
			end, _ := ansiSeqEnd(line, i)
			i = end
			continue
		}
		if line[i] != ' ' {
			return false
		}
		i++
	}
	return true
}
