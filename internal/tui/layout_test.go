package tui

import "testing"

// input builds a layoutInput with the default ratio and minimums.
func input(termRows, listLines int) layoutInput {
	return layoutInput{
		TermRows: termRows, ListLines: listLines,
		Ratio: 0.6, PreviewMin: 6, ListMin: 5,
	}
}

func TestComputeSplitsByRatio(t *testing.T) {
	got := layoutFor(input(40, 20))
	if !got.ShowPreview {
		t.Fatal("ShowPreview = false on a 40 row terminal")
	}
	avail := 40 - chrome - listBarRows - previewBorder
	if got.PreviewRows+got.ListRows != avail {
		t.Errorf("rows sum to %d, want %d", got.PreviewRows+got.ListRows, avail)
	}
	if got.PreviewRows < got.ListRows {
		t.Errorf("preview %d list %d, want the preview larger at ratio 0.6", got.PreviewRows, got.ListRows)
	}
}

// The preview absorbs the slack; the case stays above ListMin so the floor is not hit.
func TestComputePreviewAbsorbsSlack(t *testing.T) {
	many, few := layoutFor(input(40, 20)), layoutFor(input(40, 8))
	if few.ListRows != 8 {
		t.Errorf("ListRows = %d, want exactly the lines the list needs", few.ListRows)
	}
	if few.PreviewRows <= many.PreviewRows {
		t.Errorf("preview did not absorb slack: %d with 8 tasks, %d with 20", few.PreviewRows, many.PreviewRows)
	}
	if few.PreviewRows+few.ListRows != 40-chrome-listBarRows-previewBorder {
		t.Error("rows do not fill the terminal after absorbing slack")
	}
}

func TestComputeAbsorptionNeverGoesBelowListMin(t *testing.T) {
	got := layoutFor(input(40, 2))
	if got.ListRows != 5 {
		t.Errorf("ListRows = %d, want the floor of 5, not the 2 lines asked for", got.ListRows)
	}
	if got.PreviewRows+got.ListRows != 40-chrome-listBarRows-previewBorder {
		t.Error("rows do not fill the terminal after absorbing slack down to the floor")
	}
}

func TestComputeRespectsListFloorWhenTasksExceedIt(t *testing.T) {
	if got := layoutFor(input(40, 100)); got.ListRows < 5 {
		t.Errorf("ListRows = %d, want at least the floor of 5", got.ListRows)
	}
}

func TestComputeHidesPreviewOnShortTerminal(t *testing.T) {
	got := layoutFor(input(18, 5))
	if got.ShowPreview || got.PreviewRows != 0 {
		t.Errorf("layout = %+v, want the list alone on an 18 row terminal", got)
	}
	if got.ListRows != 18-chrome-listBarRows {
		t.Errorf("ListRows = %d, want every available row", got.ListRows)
	}
}

func TestComputeHonorsManualToggle(t *testing.T) {
	in := input(40, 5)
	in.PreviewHidden = true
	if got := layoutFor(in); got.ShowPreview || got.PreviewRows != 0 {
		t.Errorf("layout = %+v, want the preview off", got)
	}
}

func TestComputeNeverReturnsNegativeRows(t *testing.T) {
	for _, rows := range []int{0, 1, 3, 6, 7} {
		if got := layoutFor(input(rows, 4)); got.PreviewRows < 0 || got.ListRows < 0 {
			t.Errorf("TermRows %d gave %+v", rows, got)
		}
	}
}

// The split is the exact ratio share, so a dropped Ratio fails.
func TestComputeSplitsByRatioExactly(t *testing.T) {
	cases := []struct {
		ratio                 float64
		wantPreview, wantList int
	}{
		{0.5, 20, 21},
		{0.6, 24, 17},
		{0.75, 30, 11},
	}
	for _, c := range cases {
		in := input(48, 100) // 41 rows to split, far more list lines than any share
		in.Ratio = c.ratio
		got := layoutFor(in)
		if got.PreviewRows != c.wantPreview || got.ListRows != c.wantList {
			t.Errorf("ratio %v gave preview %d list %d, want %d and %d",
				c.ratio, got.PreviewRows, got.ListRows, c.wantPreview, c.wantList)
		}
	}
}

// The minimums hold against an uncapped list_min_rows, which at 25 on a 25 row terminal would go
// negative.
func TestComputeGuardsTheMinimumsAgainstAnUnboundedListMin(t *testing.T) {
	in := input(25, 0)
	in.ListMin = 25
	got := layoutFor(in)
	if got.PreviewRows < 0 || got.ListRows < 0 {
		t.Fatalf("layout = %+v, want no negative region", got)
	}
	if got.ShowPreview {
		t.Errorf("ShowPreview = true with no room for both minimums: %+v", got)
	}
	if got.ListRows != 25-chrome-listBarRows {
		t.Errorf("ListRows = %d, want every available row for the list", got.ListRows)
	}
}

// Five tasks need eight lines with their header, rule and filter box.
func TestComputeReservesTheListsOwnChromeRows(t *testing.T) {
	got := layoutFor(input(25, listLinesFor(5)))
	if got.ListRows < 5+listPrefixMax {
		t.Errorf("ListRows = %d, want room for 5 tasks plus %d prefix lines", got.ListRows, listPrefixMax)
	}
	if got.PreviewRows < 6 {
		t.Errorf("PreviewRows = %d, below PreviewMin once the list took its lines", got.PreviewRows)
	}
}
