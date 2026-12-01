package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/google/go-cmp/cmp"
	"github.com/mattn/go-runewidth"
)

// boxSpan measures the drawn box's width from corner to corner.
func boxSpan(t *testing.T, view string) int {
	t.Helper()
	for _, styled := range strings.Split(view, "\n") {
		line := ansi.Strip(styled)
		start, end := strings.Index(line, "┏"), strings.Index(line, "┓")
		if start < 0 || end < 0 {
			continue
		}
		return runewidth.StringWidth(line[start : end+len("┓")])
	}
	t.Fatalf("no box drawn in:\n%s", view)
	return 0
}

func TestBoxLinesDrawsTitledBorder(t *testing.T) {
	got := boxLines("new task", []string{"one", "two"}, 20, false)
	want := []string{
		"┏━━ new task ━━━━━━┓",
		"┃ one              ┃",
		"┃ two              ┃",
		"┗━━━━━━━━━━━━━━━━━━┛",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("boxLines (-want +got):\n%s", diff)
	}
}

func TestBoxLinesBareTopWithoutTitle(t *testing.T) {
	got := boxLines("", []string{"x"}, 10, false)
	if want := "┏━━━━━━━━┓"; got[0] != want {
		t.Errorf("top = %q, want %q", got[0], want)
	}
}

func TestBoxLinesCropsBodyToWidth(t *testing.T) {
	got := boxLines("", []string{strings.Repeat("x", 40)}, 10, false)
	if want := "┃ xxxxxx ┃"; got[1] != want {
		t.Errorf("body = %q, want %q", got[1], want)
	}
}

// A long title is shortened, or dropped when the box holds none of it.
func TestBoxLinesFitsALongTitle(t *testing.T) {
	got := boxLines("a very long title indeed", []string{"x"}, 10, false)
	if want := "┏━━ a... ┓"; got[0] != want {
		t.Errorf("top = %q, want the title shortened: %q", got[0], want)
	}

	got = boxLines("new task", []string{"x"}, 5, false)
	if want := "┏━━━┓"; got[0] != want {
		t.Errorf("top = %q, want the title dropped: %q", got[0], want)
	}
}

func TestBoxFitsFollowsTheTerminal(t *testing.T) {
	tests := []struct {
		name string
		cols int
		want int
		fits bool
	}{
		{"a wide terminal stops at the maximum", 200, boxMax, true},
		{"a maximum-width box still leaves its margin", 120, boxMax, true},
		{"a modest terminal keeps a margin", 90, 82, true},
		{"the narrowest terminal that keeps its margin", 48, boxMin, true},
		{"one column narrower runs edge to edge", 47, 47, true},
		{"a phone-width terminal runs edge to edge", 40, 40, true},
		{"the narrowest terminal that holds a box", boxEdgeMin, boxEdgeMin, true},
		{"narrower than that fits no box at all", boxEdgeMin - 1, boxEdgeMin - 1, false},
		{"an unsized terminal falls back to the maximum", 0, boxMax, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fits := boxFits(tt.cols, boxMax)
			if got != tt.want || fits != tt.fits {
				t.Errorf("boxFits(%d) = %d, %v; want %d, %v", tt.cols, got, fits, tt.want, tt.fits)
			}
		})
	}
}

func TestBoxFitsUncappedGrowsWithTheTerminal(t *testing.T) {
	tests := []struct {
		name string
		cols int
		want int
		fits bool
	}{
		{"a wide terminal keeps only its margin", 200, 192, true},
		{"and so does a modest one", 120, 112, true},
		{"a narrow terminal still runs edge to edge", 47, 47, true},
		{"and one narrower than a box still goes flat", boxEdgeMin - 1, boxEdgeMin - 1, false},
		{"an unsized terminal falls back to the capped maximum", 0, boxMax, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fits := boxFits(tt.cols, boxUncapped)
			if got != tt.want || fits != tt.fits {
				t.Errorf("boxFits(%d, boxUncapped) = %d, %v; want %d, %v", tt.cols, got, fits, tt.want, tt.fits)
			}
		})
	}
}

func TestBoxFitsNeverExceedsTheTerminal(t *testing.T) {
	for cols := 1; cols <= 300; cols++ {
		for _, maxWidth := range []int{boxMax, boxUncapped} {
			if got, fits := boxFits(cols, maxWidth); fits && got > cols {
				t.Fatalf("boxFits(%d, %d) = %d, wider than the terminal", cols, maxWidth, got)
			}
		}
	}
}

func TestWrapPlainHangsUnderTheText(t *testing.T) {
	got := wrapPlain("  x ", "a slug may contain a-z and 0-9 only", 20)
	want := []string{
		"  x a slug may",
		"    contain a-z and",
		"    0-9 only",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("wrapPlain (-want +got):\n%s", diff)
	}
}

func TestWrapPlainLeavesShortTextAlone(t *testing.T) {
	for _, width := range []int{80, 0} {
		got := wrapPlain("  x ", "too short to wrap", width)
		if diff := cmp.Diff([]string{"  x too short to wrap"}, got); diff != "" {
			t.Errorf("wrapPlain at width %d (-want +got):\n%s", width, diff)
		}
	}
}

// Each line of multi-line text wraps on its own, since a newline left inside a row would break
// any box.
func TestWrapPlainSplitsEveryLine(t *testing.T) {
	for _, width := range []int{40, 0} {
		got := wrapPlain("x ", "exit 1\nfatal: bad", width)
		if diff := cmp.Diff([]string{"x exit 1", "  fatal: bad"}, got); diff != "" {
			t.Errorf("wrapPlain at width %d (-want +got):\n%s", width, diff)
		}
	}
}

func TestCenterLinesPlacesBoxInTheTerminal(t *testing.T) {
	got := centerLines([]string{"ab"}, 5, 6, 2)
	want := []string{"", "", "  ab", "", ""}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("centerLines (-want +got):\n%s", diff)
	}
}

func TestCenterLinesLeavesAnUnsizedTerminalAlone(t *testing.T) {
	got := centerLines([]string{"ab"}, 0, 0, 2)
	if diff := cmp.Diff([]string{"ab"}, got); diff != "" {
		t.Errorf("centerLines (-want +got):\n%s", diff)
	}
}

func TestCenterLinesClipsABoxTallerThanTheTerminal(t *testing.T) {
	got := centerLines([]string{"a", "b", "c", "d"}, 2, 0, 1)
	if diff := cmp.Diff([]string{"a", "b"}, got); diff != "" {
		t.Errorf("centerLines (-want +got):\n%s", diff)
	}
}

func TestOverlayBoxKeepsTheBackdropBesideIt(t *testing.T) {
	backdrop := []string{"aaaaaaaaaa", "bbbbbbbbbb", "cccccccccc", "dddddddddd"}
	got := overlayBox(backdrop, []string{"┏━┓", "┗━┛"}, 4, 10, 3, -1)
	want := []string{"aaaaaaaaaa", "bbb┏━┓bbbb", "ccc┗━┛cccc", "dddddddddd"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("overlayBox (-want +got):\n%s", diff)
	}
}

// A styled backdrop row is spliced by display cell, keeping the terminal width.
func TestOverlayBoxSplicesStyledRowsByCell(t *testing.T) {
	row := "\x1b[34m" + strings.Repeat("━", 10) + "\x1b[0m"
	got := overlayBox([]string{row}, []string{"┃x┃"}, 1, 10, 3, -1)
	if w := ansi.StringWidth(got[0]); w != 10 {
		t.Errorf("row width = %d, want 10: %q", w, got[0])
	}
	if !strings.Contains(got[0], "┃x┃") {
		t.Errorf("row lost the box: %q", got[0])
	}
}

func TestOverlayBoxLeavesAnUnsizedTerminalAlone(t *testing.T) {
	box := []string{"┏━┓", "┗━┛"}
	if diff := cmp.Diff(box, overlayBox(nil, box, 0, 0, 3, -1)); diff != "" {
		t.Errorf("overlayBox (-want +got):\n%s", diff)
	}
}
