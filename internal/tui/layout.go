// Package tui renders the dashboard.
package tui

// chrome is the fixed overhead under the list, one row per Model.statusLines entry.
const chrome = 4

// listBarRows is the heavy rule and PR bar above the list, always reserved so
// the layout never shifts. That rule also closes the preview.
const listBarRows = 2

// dashboardChrome is every row reserved outside the preview and list, shared by
// layoutFor and dashboardView's short-terminal guard so they cannot drift.
const dashboardChrome = chrome + listBarRows

// previewBorder is the preview's titled rule, paid only while it shows.
const previewBorder = 1

// previewBodyPad is the blank rows at the bottom of the preview body, spent
// inside the preview region so the bar and list keep their rows.
const previewBodyPad = 1

// previewMinTermRows is the terminal height below which the preview hides.
const previewMinTermRows = 20

// layoutInput is everything layoutFor needs. Filter state is absent on purpose:
// filtering must not move rows under the cursor.
type layoutInput struct {
	TermRows int

	// ListLines is the list region's wanted lines, its header and filter box
	// included so the preview cannot take a task row's space. Zero means no cap.
	ListLines int

	Ratio         float64
	PreviewMin    int
	ListMin       int
	PreviewHidden bool
}

// screenLayout is the resolved height of each region.
type screenLayout struct {
	PreviewRows int
	ListRows    int
	ShowPreview bool
}

// layoutFor splits the terminal: the preview takes Ratio of the rows past its
// border, and a list needing less shrinks (never below ListMin) to give it more.
func layoutFor(in layoutInput) screenLayout {
	avail := in.TermRows - dashboardChrome
	if avail < 1 {
		return screenLayout{}
	}
	split := avail - previewBorder
	// Without the PreviewMin+ListMin test a large ListMin goes negative below.
	if in.PreviewHidden || in.TermRows < previewMinTermRows || split < in.PreviewMin+in.ListMin {
		return screenLayout{ListRows: avail}
	}

	preview := max(int(float64(split)*in.Ratio), in.PreviewMin)
	list := split - preview

	if in.ListLines > 0 {
		list = min(list, in.ListLines)
	}
	list = max(list, in.ListMin)
	preview = split - list
	return screenLayout{PreviewRows: preview, ListRows: list, ShowPreview: true}
}
