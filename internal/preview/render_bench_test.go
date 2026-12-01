package preview

import (
	"strings"
	"testing"
)

// benchLines looks like a Claude Code screen: truecolor SGR, box drawing,
// CJK and plain prose, some wider than the 120 columns they are fitted to.
var benchLines = func() []string {
	lines := []string{
		"\x1b[38;2;215;119;87m╭" + strings.Repeat("─", 118) + "╮\x1b[0m",
		"\x1b[38;2;215;119;87m│\x1b[0m \x1b[1m✻ Welcome to Claude Code!\x1b[22m" + strings.Repeat(" ", 60) + "\x1b[38;2;215;119;87m│\x1b[0m",
		"\x1b[38;2;153;153;153m  ⎿  Read internal/preview/render.go (283 lines)\x1b[39m",
		"  \x1b[38;2;78;186;101m+\x1b[39m func FitCells(line string, cols int) string { // " + strings.Repeat("crop and pad ", 10),
		"\x1b[48;2;55;34;44m\x1b[38;2;255;255;255m-\x1b[0m   return preview.PadCells(preview.CropANSI(line, cols), cols)",
		"● 日本語のテキストと中文字符混合在一起，测试宽字符的裁剪行为是否正确。" + strings.Repeat("宽", 30),
		"",
		"> \x1b[7m \x1b[27m",
	}
	var out []string
	for len(out) < 30 {
		out = append(out, lines...)
	}
	return out[:30]
}()

// FitCells fits one 30 line screen to 120 columns in one pass.
func BenchmarkFitCells(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		for _, l := range benchLines {
			_ = FitCells(l, 120)
		}
	}
}

// The two-pass crop and pad fits the same screen, for comparison with FitCells.
func BenchmarkCropThenPad(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		for _, l := range benchLines {
			_ = PadCells(CropANSI(l, 120), 120)
		}
	}
}
