package ui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

var ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]")

// visibleWidth is the on-screen width of a rendered line: strip ANSI, then use
// the same conservative measure the UI uses to size rows.
func visibleWidth(s string) int {
	return dispWidth(ansiRE.ReplaceAllString(s, ""))
}

func press(t *testing.T, m Model, s string) Model {
	t.Helper()
	for _, r := range s {
		nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = nm.(Model)
	}
	return m
}

// loadedModel returns a model that has finished its initial (synthetic) load.
func loadedModel(t *testing.T, dir string) Model {
	t.Helper()
	m := New(dir, 180)
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = nm.(Model)
	msg := loadDirCmd(0, dir)() // executes the load command synchronously
	nm, _ = m.Update(msg)
	return nm.(Model)
}

func TestViewRendersOverviewAndNavigates(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.png", "b.pdf", "c.zip", "big.mp4"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := loadedModel(t, dir)

	out := m.View()
	if !strings.Contains(out, "fkill") {
		t.Fatalf("header missing from view:\n%s", out)
	}
	if !strings.Contains(out, "a.png") {
		t.Fatalf("entry not rendered:\n%s", out)
	}
	// View must be exactly window height (no jitter).
	if got := strings.Count(out, "\n") + 1; got != 30 {
		t.Errorf("expected 30 lines, got %d", got)
	}

	// Navigation, marking, sorting, hidden-toggle must not panic and must
	// keep the cursor in range.
	m = press(t, m, "jjjjkk s S . ")
	if m.cursor < 0 || m.cursor >= len(m.entries) {
		t.Fatalf("cursor out of range: %d (len=%d)", m.cursor, len(m.entries))
	}
	_ = m.View()
}

// TestNastyFilenamesDoNotCorruptFrame reproduces the reported rendering bug:
// filenames with control characters or combining marks must not add physical
// lines or make any row exceed the terminal width (either of which wraps the
// terminal and corrupts the whole frame).
func TestNastyFilenamesDoNotCorruptFrame(t *testing.T) {
	dir := t.TempDir()
	nasty := []string{
		"tab\there.mov",        // embedded TAB
		"newline\nhere.mov",    // embedded NEWLINE (the frame-shredder)
		"zero​width‍space.txt", // zero-width chars
		"Screen Recording क्ष्मूलपुपुपुपवावि.mov", // Devanagari combining marks
		"plain-normal-file.pdf",
	}
	for _, n := range nasty {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %q: %v", n, err)
		}
	}

	// Includes terminals shorter than headerRows+3+footerRows: bodyRows() floors
	// the body at 3, so without the View() height clamp these emit more lines
	// than the screen is tall and corrupt the frame.
	for _, dims := range [][2]int{{120, 40}, {80, 24}, {40, 15}, {20, 12}, {80, 8}, {80, 3}, {80, 1}} {
		w, h := dims[0], dims[1]
		m := New(dir, 180)
		nm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
		m = nm.(Model)
		nm, _ = m.Update(loadDirCmd(0, dir)())
		m = nm.(Model)

		out := m.View()
		lines := strings.Split(out, "\n")
		if len(lines) != h {
			t.Errorf("[%dx%d] expected exactly %d lines, got %d (embedded newline leaked?)", w, h, h, len(lines))
		}
		for i, ln := range lines {
			if vw := visibleWidth(ln); vw > w {
				t.Errorf("[%dx%d] line %d width %d exceeds terminal width %d -> would wrap: %q", w, h, i, vw, w, ln)
			}
		}
	}
}

// TestMarksPrunedWhenEntriesShrink covers findings #10/#13: marks for entries
// that vanish (deleted, or hidden by a filter) must be dropped so the "N marked"
// count and the acted-on set agree.
func TestMarksPrunedWhenEntriesShrink(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.pdf", "b.pdf", "c.pdf"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := loadedModel(t, dir)
	m = press(t, m, "a") // mark all
	if len(m.marked) != 3 {
		t.Fatalf("expected 3 marked, got %d", len(m.marked))
	}
	os.Remove(filepath.Join(dir, "a.pdf"))
	os.Remove(filepath.Join(dir, "b.pdf"))
	nm, _ := m.Update(loadDirCmd(0, dir)())
	m = nm.(Model)
	if len(m.marked) != 1 {
		t.Errorf("marks not pruned after refresh: %d marked but %d entries", len(m.marked), len(m.entries))
	}
}

func TestHelpAndConfirmFlow(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "doc.pdf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := loadedModel(t, dir)

	// Help overlay.
	m = press(t, m, "?")
	if !strings.Contains(m.View(), "Keys") {
		t.Error("help view should list keys")
	}
	m = press(t, m, "?") // any key closes
	if m.mode != modeBrowse {
		t.Error("help should close back to browse")
	}

	// Delete confirmation (does not execute — we cancel).
	m = press(t, m, "d")
	if m.mode != modeConfirm {
		t.Fatalf("d should open a confirm, mode=%v", m.mode)
	}
	if !strings.Contains(m.View(), "Trash") {
		t.Error("delete confirm should mention Trash")
	}
	m = press(t, m, "n")
	if m.mode != modeBrowse {
		t.Error("n should cancel the confirm")
	}
	// The file is still there (nothing was deleted).
	if _, err := os.Stat(filepath.Join(dir, "doc.pdf")); err != nil {
		t.Error("file should be untouched after cancelling delete")
	}

	// Group preview should also open a confirm mentioning type folders.
	m = press(t, m, "g")
	if m.mode != modeConfirm || !strings.Contains(m.View(), "type folders") {
		t.Errorf("g should preview grouping into type folders:\n%s", m.View())
	}
}

// TestConfirmVisibleWhileLoading: a refresh (opDoneMsg → reload) can set
// loading while a confirm dialog is open. The dialog still answers to y/enter,
// so it must stay on screen — an invisible-but-armed destructive prompt lets a
// stray keypress trash files with no dialog visible.
func TestConfirmVisibleWhileLoading(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "doc.pdf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := loadedModel(t, dir)
	m = press(t, m, "d")
	if m.mode != modeConfirm {
		t.Fatalf("d should open a confirm, mode=%v", m.mode)
	}
	m.loading = true // a background refresh completes mid-decision
	if out := m.View(); !strings.Contains(out, "Trash") {
		t.Fatalf("open confirm dialog hidden behind the loading screen:\n%s", out)
	}
}

// TestCursorFollowsItemAcrossResort: a background du result re-sorts the list
// (default sort is size-descending). The cursor must stay on the item the
// user was looking at — with a raw index, the very next d would target
// whatever big directory jumped into that slot.
func TestCursorFollowsItemAcrossResort(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"big.bin", "small.bin"} {
		size := 10
		if n == "big.bin" {
			size = 1000
		}
		if err := os.WriteFile(filepath.Join(dir, n), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sub := filepath.Join(dir, "hugedir")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	m := loadedModel(t, dir)

	// Sorted size-desc with the dir unsized: big.bin, small.bin, hugedir.
	m = press(t, m, "j") // cursor onto small.bin
	if e, ok := m.current(); !ok || e.Name != "small.bin" {
		t.Fatalf("setup: expected cursor on small.bin, got %+v", e)
	}
	// du finishes: hugedir is enormous and jumps to the top slot.
	nm, _ := m.Update(sizesLoadedMsg{seq: 0, dir: dir, sizes: map[string]int64{sub: 1 << 30}})
	m = nm.(Model)
	if e, ok := m.current(); !ok || e.Name != "small.bin" {
		t.Fatalf("cursor retargeted by background re-sort: now on %q", e.Name)
	}
}
