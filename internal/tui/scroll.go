package tui

// pageSize is one page step: height-1, leaving a line of overlap as less does.
func pageSize(height int) int {
	return max(height-1, 1)
}

// clampOffset clamps a window offset as clipLines does; height <= 0 or content
// that fits clamps to 0.
func clampOffset(offset, lineCount, height int) int {
	if height <= 0 || lineCount <= height {
		return 0
	}
	return clamp(offset, 0, lineCount-height)
}

// clamp limits v to [lo, hi].
func clamp(v, lo, hi int) int { return min(max(v, lo), hi) }

// clipLines returns the clamped [offset, offset+height) window of lines;
// height <= 0 means unbounded.
func clipLines(lines []string, height, offset int) []string {
	if height <= 0 || len(lines) <= height {
		return lines
	}
	offset = clampOffset(offset, len(lines), height)
	return lines[offset : offset+height]
}

// adjustScroll moves *scroll by delta and clamps it, so it never drifts past
// either end.
func adjustScroll(scroll *int, delta, lineCount, height int) {
	*scroll = clampOffset(*scroll+delta, lineCount, height)
}

// scrollPage moves *scroll one page down, or up, and clamps it.
func scrollPage(scroll *int, down bool, lineCount, height int) {
	delta := pageSize(height)
	if !down {
		delta = -delta
	}
	adjustScroll(scroll, delta, lineCount, height)
}

// ensureRangeVisible minimally moves *scroll to show [start, end), favoring
// start when both cannot fit.
func ensureRangeVisible(scroll *int, start, end, lineCount, height int) {
	if height <= 0 || start < 0 || end <= start {
		return
	}
	if start < *scroll {
		*scroll = start
	} else if start >= *scroll+height {
		*scroll = start - height + 1
	}
	if want := end - height; want > *scroll && want <= start {
		*scroll = want
	}
	*scroll = clampOffset(*scroll, lineCount, height)
}

// modalHeight is the lines a full-screen modal may use before scrolling; 0
// means unbounded on an unsized terminal.
func (m Model) modalHeight() int {
	if m.termRows <= 0 {
		return 0
	}
	return max(m.termRows-1, 1)
}
