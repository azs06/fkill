// Package ui implements the Bubble Tea terminal interface for fkill: a
// file-manager-style folder browser with an overview header, safe delete,
// grouping, undo, and on-demand duplicate detection.
package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"fkill/internal/dedup"
	"fkill/internal/fsops"
	"fkill/internal/scan"
)

// ---- layout constants -------------------------------------------------------

const (
	headerRows  = 5
	footerRows  = 2
	rowOverhead = 32 // fixed columns per list row (see renderRow)
)

// ---- styles -----------------------------------------------------------------

var (
	titleStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("62")).Padding(0, 1)
	pathStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("75"))
	statsStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	catStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("109"))
	cursorLineStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("238"))
	markStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	dirStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("75")).Bold(true)
	staleStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("208"))
	dimStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	sizeStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	footerStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	errStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true)
	okStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	warnStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	spinnerStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("62"))
	bannerStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true)
	taglineStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Italic(true)
)

// ---- loading banner ---------------------------------------------------------

// bannerGlyphs is a tiny 5-row block font for the letters in "FKILL"; the
// splash banner is assembled from it so every row stays exactly aligned.
var bannerGlyphs = map[rune][5]string{
	'F': {"█████", "█    ", "████ ", "█    ", "█    "},
	'K': {"█   █", "█  █ ", "███  ", "█  █ ", "█   █"},
	'I': {"███", " █ ", " █ ", " █ ", "███"},
	'L': {"█    ", "█    ", "█    ", "█    ", "█████"},
}

func buildBanner(word string) []string {
	rows := make([]string, 5)
	for i, ch := range word {
		g, ok := bannerGlyphs[ch]
		if !ok {
			continue
		}
		for r := 0; r < 5; r++ {
			if i > 0 {
				rows[r] += " "
			}
			rows[r] += g[r]
		}
	}
	return rows
}

var (
	bannerLines = buildBanner("FKILL")
	bannerWidth = lipgloss.Width(bannerLines[0])
)

// ---- model ------------------------------------------------------------------

type mode int

const (
	modeBrowse mode = iota
	modeConfirm
	modeDedupRunning
	modeDedupResults
	modeHelp
)

type sortKey int

const (
	sortSize sortKey = iota
	sortName
	sortModified
	sortCategory
	sortCount // sentinel: number of sort keys
)

// Model is the Bubble Tea model.
type Model struct {
	root string // the folder the tool was launched on; navigation can't go above it
	cwd  string // directory currently displayed

	all     []scan.Entry // everything in cwd
	entries []scan.Entry // filtered + sorted view of all
	cursor  int
	offset  int
	marked  map[string]bool // absolute path -> marked

	sort       sortKey
	sortDesc   bool
	showHidden bool
	staleDays  int

	mode     mode
	prevMode mode
	width    int
	height   int

	loading       bool
	sizesPending  bool
	splashInitial bool // show the ASCII splash until the first scan (incl. sizing) completes
	spinner       spinner.Model

	// scanSeq is bumped on every openDir/reload; async results carry the seq
	// they were launched with, so a stale listing or du result that arrives
	// after the user moved on can never overwrite fresher state.
	scanSeq    int
	sizeCancel context.CancelFunc // stops the in-flight du when its result can't matter anymore

	totalSize int64
	byCat     []scan.CategoryStat

	status    string
	statusErr bool

	// confirm dialog
	confirmTitle  string
	confirmLines  []string
	confirmDanger bool
	confirmCmd    func() tea.Cmd

	// dedup results
	dupGroups []dedup.DupGroup
	dupCursor int
}

// New builds the initial model rooted at dir.
func New(root string, staleDays int) Model {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = spinnerStyle
	return Model{
		root:          root,
		cwd:           root,
		marked:        map[string]bool{},
		sort:          sortSize,
		sortDesc:      true,
		staleDays:     staleDays,
		mode:          modeBrowse,
		width:         80,
		height:        24,
		loading:       true,
		splashInitial: true,
		spinner:       sp,
	}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.spinner.Tick, loadDirCmd(m.scanSeq, m.root))
}

// ---- messages & commands ----------------------------------------------------

type listLoadedMsg struct {
	seq     int
	dir     string
	entries []scan.Entry
	err     error
}

type sizesLoadedMsg struct {
	seq   int
	dir   string
	sizes map[string]int64
}

type dedupDoneMsg struct {
	groups []dedup.DupGroup
	err    error
}

type opDoneMsg struct {
	status    string
	isError   bool
	refresh   bool
	thenDedup bool
	dedupRoot string // the folder the dedup flow was running in when thenDedup is set
}

func loadDirCmd(seq int, dir string) tea.Cmd {
	return func() tea.Msg {
		entries, err := scan.ListDir(dir)
		return listLoadedMsg{seq: seq, dir: dir, entries: entries, err: err}
	}
}

func computeSizesCmd(ctx context.Context, seq int, dir string, dirPaths []string) tea.Cmd {
	return func() tea.Msg {
		return sizesLoadedMsg{seq: seq, dir: dir, sizes: scan.ComputeDirSizes(ctx, dirPaths)}
	}
}

func dedupCmd(root string) tea.Cmd {
	return func() tea.Msg {
		groups, err := dedup.Find(root, nil)
		return dedupDoneMsg{groups: groups, err: err}
	}
}

func trashCmd(paths []string, thenDedup bool, dedupRoot string) tea.Cmd {
	return func() tea.Msg {
		if err := fsops.Trash(paths); err != nil {
			return opDoneMsg{status: err.Error(), isError: true}
		}
		return opDoneMsg{
			status:    fmt.Sprintf("Moved %d item(s) to Trash", len(paths)),
			refresh:   !thenDedup,
			thenDedup: thenDedup,
			dedupRoot: dedupRoot,
		}
	}
}

func groupCmd(plan fsops.GroupPlan) tea.Cmd {
	return func() tea.Msg {
		manifest, done, err := fsops.ApplyGroup(plan)
		if err != nil {
			return opDoneMsg{status: "Group error: " + err.Error(), isError: true, refresh: true}
		}
		msg := fmt.Sprintf("Grouped %d file(s)", done)
		if manifest != "" {
			msg += " · undo with u"
		}
		return opDoneMsg{status: msg, refresh: true}
	}
}

func undoCmd(dir string) tea.Cmd {
	return func() tea.Msg {
		mp, err := fsops.FindLatestManifest(dir)
		if err != nil || mp == "" {
			return opDoneMsg{status: "No grouping to undo in this folder", isError: true}
		}
		n, pending, err := fsops.Undo(mp)
		if err != nil {
			return opDoneMsg{status: "Undo error: " + err.Error(), isError: true, refresh: true}
		}
		if pending > 0 {
			// A partial undo must not read as success: the skipped moves are
			// still sitting in their category folders awaiting a retry.
			return opDoneMsg{
				status:  fmt.Sprintf("Undid %d of %d move(s); %d skipped (original path occupied) — press u to retry", n, n+pending, pending),
				isError: true,
				refresh: true,
			}
		}
		return opDoneMsg{status: fmt.Sprintf("Undid %d move(s)", n), refresh: true}
	}
}

// ---- update -----------------------------------------------------------------

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.clampView()
		return m, nil

	case listLoadedMsg:
		if msg.seq != m.scanSeq || msg.dir != m.cwd {
			return m, nil // stale load from a directory or scan we already left
		}
		m.loading = false
		if msg.err != nil {
			m.status = msg.err.Error()
			m.statusErr = true
			m.all, m.entries = nil, nil
			m.sizesPending = false
			m.splashInitial = false // never leave the splash stranded over an error
			return m, nil
		}
		m.all = msg.entries
		m.rebuild()
		m.clampView()
		var dirPaths []string
		for _, e := range m.all {
			if e.IsDir {
				dirPaths = append(dirPaths, e.Path)
			}
		}
		if len(dirPaths) > 0 {
			m.sizesPending = true
			ctx, cancel := context.WithCancel(context.Background())
			m.sizeCancel = cancel
			sizes := computeSizesCmd(ctx, m.scanSeq, m.cwd, dirPaths)
			// On the very first load we hold the splash until sizes are ready,
			// so keep the spinner ticking through the (slow) du phase.
			if m.splashInitial {
				return m, tea.Batch(m.spinner.Tick, sizes)
			}
			return m, sizes
		}
		m.sizesPending = false
		m.splashInitial = false
		return m, nil

	case sizesLoadedMsg:
		if msg.seq != m.scanSeq || msg.dir != m.cwd {
			return m, nil // a newer scan owns the screen; drop the stale sizes
		}
		if m.sizeCancel != nil {
			m.sizeCancel() // scan finished; release its context
			m.sizeCancel = nil
		}
		for i := range m.all {
			if m.all[i].IsDir {
				if s, ok := msg.sizes[m.all[i].Path]; ok {
					m.all[i].Size = s
					m.all[i].SizeKnown = true
				}
			}
		}
		m.sizesPending = false
		m.splashInitial = false // first scan fully done — reveal the list from now on
		m.rebuild()
		m.clampView()
		return m, nil

	case dedupDoneMsg:
		if m.mode != modeDedupRunning {
			return m, nil // the scan was abandoned (esc) or superseded; drop it
		}
		if msg.err != nil {
			m.status, m.statusErr, m.mode = msg.err.Error(), true, modeBrowse
			return m, nil
		}
		if len(msg.groups) == 0 {
			m.status, m.statusErr, m.mode = "No duplicate files found", false, modeBrowse
			return m, nil
		}
		m.dupGroups = msg.groups
		m.dupCursor = 0
		m.mode = modeDedupResults
		return m, nil

	case opDoneMsg:
		m.status = msg.status
		m.statusErr = msg.isError
		if msg.refresh || msg.thenDedup {
			// Only a message that changed the filesystem invalidates marks; a
			// pure-error no-op must not wipe a carefully built selection.
			m.marked = map[string]bool{}
		}
		if msg.thenDedup && !msg.isError {
			if m.mode == modeBrowse && m.cwd == msg.dedupRoot {
				// Re-run dedup AND refresh the browse listing so, after trashing
				// duplicates, neither view still references the deleted files.
				m.mode = modeDedupRunning
				return m, tea.Batch(m.spinner.Tick, dedupCmd(m.cwd), m.reload())
			}
			// The user navigated away or opened another dialog while the trash
			// ran: don't hijack their state with a forced dedup re-run.
			return m, m.reload()
		}
		if msg.refresh {
			return m, m.reload()
		}
		return m, nil

	case spinner.TickMsg:
		if m.mode == modeDedupRunning || m.loading || (m.splashInitial && m.sizesPending) {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		if m.sizeCancel != nil {
			m.sizeCancel() // don't leave a du running after we exit
			m.sizeCancel = nil
		}
		return m, tea.Quit
	}
	switch m.mode {
	case modeConfirm:
		switch key {
		case "y", "Y", "enter":
			cmd := m.confirmCmd
			m.mode = modeBrowse
			m.status, m.statusErr = "", false
			if cmd != nil {
				return m, cmd()
			}
			return m, nil
		case "n", "N", "esc":
			m.mode = m.prevMode
			m.status, m.statusErr = "Cancelled", false
			return m, nil
		}
		return m, nil
	case modeHelp:
		m.mode = m.prevMode
		return m, nil
	case modeDedupRunning:
		if key == "esc" {
			// Return to browsing; the scan's eventual result is dropped by the
			// mode guard on dedupDoneMsg.
			m.mode = modeBrowse
			m.status, m.statusErr = "Duplicate scan abandoned", false
		}
		return m, nil
	case modeDedupResults:
		return m.handleDedupKey(key)
	default:
		return m.handleBrowseKey(key)
	}
}

func (m Model) handleBrowseKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "q":
		if m.sizeCancel != nil {
			m.sizeCancel() // don't leave a du running after we exit
			m.sizeCancel = nil
		}
		return m, tea.Quit
	case "up", "k":
		m.cursor--
		m.clampView()
	case "down", "j":
		m.cursor++
		m.clampView()
	case "pgup":
		m.cursor -= m.bodyRows()
		m.clampView()
	case "pgdown":
		m.cursor += m.bodyRows()
		m.clampView()
	case "home":
		m.cursor = 0
		m.clampView()
	case "end":
		m.cursor = len(m.entries) - 1
		m.clampView()
	case "enter", "right", "l":
		if e, ok := m.current(); ok && e.IsDir {
			return m, m.openDir(e.Path)
		}
	case "backspace", "left", "h":
		if m.cwd != m.root {
			return m, m.openDir(filepath.Dir(m.cwd))
		}
		m.status, m.statusErr = "Already at root", false
	case " ":
		if e, ok := m.current(); ok {
			if m.marked[e.Path] {
				delete(m.marked, e.Path)
			} else {
				m.marked[e.Path] = true
			}
			m.cursor++
			m.clampView()
		}
	case "a":
		if len(m.marked) > 0 {
			m.marked = map[string]bool{}
		} else {
			for _, e := range m.entries {
				m.marked[e.Path] = true
			}
		}
	case "s":
		m.sort = (m.sort + 1) % sortCount
		m.rebuild()
		m.clampView()
	case "S":
		m.sortDesc = !m.sortDesc
		m.rebuild()
		m.clampView()
	case ".":
		m.showHidden = !m.showHidden
		m.rebuild()
		m.clampView()
	case "r":
		return m, m.reload()
	case "?":
		m.prevMode, m.mode = modeBrowse, modeHelp
	case "d":
		return m.startDelete()
	case "g":
		return m.startGroup()
	case "u":
		return m.startUndo()
	case "f":
		m.status, m.statusErr, m.mode = "", false, modeDedupRunning
		return m, tea.Batch(m.spinner.Tick, dedupCmd(m.cwd))
	}
	return m, nil
}

func (m Model) handleDedupKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "q", "esc":
		m.mode = modeBrowse
	case "up", "k":
		if m.dupCursor > 0 {
			m.dupCursor--
		}
	case "down", "j":
		if m.dupCursor < len(m.dupGroups)-1 {
			m.dupCursor++
		}
	case "?":
		m.prevMode, m.mode = modeDedupResults, modeHelp
	case "d":
		if m.dupCursor < len(m.dupGroups) {
			g := m.dupGroups[m.dupCursor]
			if len(g.Paths) >= 2 {
				extras := g.Paths[1:]
				lines := []string{"KEEP:  " + sanitize(shortPath(g.Paths[0]))}
				for _, p := range extras {
					lines = append(lines, "TRASH: "+sanitize(shortPath(p)))
				}
				m.confirmTitle = fmt.Sprintf("Trash %d duplicate(s), keep 1?", len(extras))
				m.confirmLines = lines
				m.confirmDanger = true
				ex, root := extras, m.cwd
				m.confirmCmd = func() tea.Cmd { return trashCmd(ex, true, root) }
				m.prevMode, m.mode = modeDedupResults, modeConfirm
			}
		}
	}
	return m, nil
}

// ---- action starters --------------------------------------------------------

func (m Model) startDelete() (tea.Model, tea.Cmd) {
	targets := m.selectedPaths()
	if len(targets) == 0 {
		m.status, m.statusErr = "Nothing selected", false
		return m, nil
	}
	m.confirmTitle = fmt.Sprintf("Move %d item(s) to Trash?", len(targets))
	m.confirmLines = trashPreviewLines(m, targets)
	m.confirmDanger = true
	t := targets
	m.confirmCmd = func() tea.Cmd { return trashCmd(t, false, "") }
	m.prevMode, m.mode = modeBrowse, modeConfirm
	return m, nil
}

func (m Model) startGroup() (tea.Model, tea.Cmd) {
	files := make([]fsops.FileItem, 0, len(m.all))
	for _, e := range m.all {
		files = append(files, fsops.FileItem{Path: e.Path, Name: e.Name, Category: e.Category, IsDir: e.IsDir})
	}
	plan := fsops.PlanGroup(m.cwd, files)
	if len(plan.Moves) == 0 {
		m.status, m.statusErr = "Nothing to group (no categorizable loose files here)", false
		return m, nil
	}
	m.confirmTitle = "Group loose files into type folders?"
	m.confirmLines = groupPreviewLines(plan)
	m.confirmDanger = false
	p := plan
	m.confirmCmd = func() tea.Cmd { return groupCmd(p) }
	m.prevMode, m.mode = modeBrowse, modeConfirm
	return m, nil
}

func (m Model) startUndo() (tea.Model, tea.Cmd) {
	m.confirmTitle = "Undo the last grouping in this folder?"
	m.confirmLines = []string{"Reverses the moves recorded in the newest .fkill-manifest file."}
	m.confirmDanger = false
	dir := m.cwd
	m.confirmCmd = func() tea.Cmd { return undoCmd(dir) }
	m.prevMode, m.mode = modeBrowse, modeConfirm
	return m, nil
}

// ---- model helpers ----------------------------------------------------------

func (m Model) current() (scan.Entry, bool) {
	if len(m.entries) > 0 && m.cursor >= 0 && m.cursor < len(m.entries) {
		return m.entries[m.cursor], true
	}
	return scan.Entry{}, false
}

func (m Model) selectedPaths() []string {
	if len(m.marked) > 0 {
		out := make([]string, 0, len(m.marked))
		for _, e := range m.entries { // preserve display order
			if m.marked[e.Path] {
				out = append(out, e.Path)
			}
		}
		return out
	}
	if e, ok := m.current(); ok {
		return []string{e.Path}
	}
	return nil
}

func (m *Model) openDir(dir string) tea.Cmd {
	if m.sizeCancel != nil {
		m.sizeCancel() // the previous directory's du result can't matter anymore
		m.sizeCancel = nil
	}
	m.cwd = dir
	m.cursor, m.offset = 0, 0
	m.all, m.entries = nil, nil
	m.marked = map[string]bool{}
	m.byCat, m.totalSize = nil, 0
	m.loading = true
	m.sizesPending = false
	m.splashInitial = false // the splash belongs to the first scan only
	m.status, m.statusErr = "", false
	m.scanSeq++
	return tea.Batch(m.spinner.Tick, loadDirCmd(m.scanSeq, dir))
}

func (m *Model) reload() tea.Cmd {
	if m.sizeCancel != nil {
		m.sizeCancel() // a fresh scan supersedes the in-flight du
		m.sizeCancel = nil
	}
	m.loading = true
	m.sizesPending = false
	m.status, m.statusErr = "", false
	m.scanSeq++
	return tea.Batch(m.spinner.Tick, loadDirCmd(m.scanSeq, m.cwd))
}

func (m *Model) rebuild() {
	// Remember what the cursor is on by path: a background du result can
	// re-sort the list at any moment, and a raw index would silently retarget
	// the cursor — the very next space/d would then act on a different item
	// than the one the user was looking at.
	curPath := ""
	if e, ok := m.current(); ok {
		curPath = e.Path
	}
	filtered := make([]scan.Entry, 0, len(m.all))
	for _, e := range m.all {
		if !m.showHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		filtered = append(filtered, e)
	}
	sortEntries(filtered, m.sort, m.sortDesc)
	m.entries = filtered
	if curPath != "" {
		for i := range filtered {
			if filtered[i].Path == curPath {
				m.cursor = i
				break
			}
		}
	}

	// Drop marks for entries that are no longer visible, so the "N marked"
	// count, select-all, and the acted-on set all stay in agreement.
	if len(m.marked) > 0 {
		visible := make(map[string]bool, len(filtered))
		for _, e := range filtered {
			visible[e.Path] = true
		}
		for p := range m.marked {
			if !visible[p] {
				delete(m.marked, p)
			}
		}
	}

	// Totals and the category breakdown reflect exactly what's listed, so the
	// header count matches the visible rows (hidden dotfiles are excluded here
	// too, and reappear in the totals when you toggle them on).
	var total int64
	stats := map[string]*scan.CategoryStat{}
	for _, e := range filtered {
		total += e.Size
		s := stats[e.Category]
		if s == nil {
			s = &scan.CategoryStat{Category: e.Category}
			stats[e.Category] = s
		}
		s.Count++
		s.Size += e.Size
	}
	m.totalSize = total
	list := make([]scan.CategoryStat, 0, len(stats))
	for _, s := range stats {
		list = append(list, *s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Size > list[j].Size })
	m.byCat = list
}

func (m *Model) clampView() {
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(m.entries) {
		m.cursor = len(m.entries) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	rows := m.bodyRows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+rows {
		m.offset = m.cursor - rows + 1
	}
	// Never scroll further than needed to fill the viewport; without this, a
	// list that shrinks (filter/refresh) can leave offset stranded high, hiding
	// most entries even though they'd fit on screen.
	if maxOffset := max(0, len(m.entries)-rows); m.offset > maxOffset {
		m.offset = maxOffset
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m Model) bodyRows() int {
	return max(3, m.height-headerRows-footerRows)
}

func sortEntries(es []scan.Entry, key sortKey, desc bool) {
	sort.SliceStable(es, func(i, j int) bool {
		// Swap the operands for descending order rather than negating the
		// result: `!less` reports true for BOTH orderings of equal elements,
		// which violates strict weak ordering and voids the sort's stability.
		if desc {
			i, j = j, i
		}
		switch key {
		case sortSize:
			return es[i].Size < es[j].Size
		case sortName:
			return strings.ToLower(es[i].Name) < strings.ToLower(es[j].Name)
		case sortModified:
			return es[i].ModTime.Before(es[j].ModTime)
		case sortCategory:
			if es[i].Category == es[j].Category {
				return strings.ToLower(es[i].Name) < strings.ToLower(es[j].Name)
			}
			return es[i].Category < es[j].Category
		}
		return false
	})
}

// ---- view -------------------------------------------------------------------

func (m Model) View() string {
	if m.width <= 0 {
		return "loading…"
	}
	var body []string
	switch {
	// A pending destructive question always wins the screen: a refresh can set
	// m.loading while a confirm is open, and y/enter would still execute the
	// dialog's action — it must never be invisible while it can be answered.
	case m.mode == modeConfirm:
		body = m.viewConfirm()
	case m.mode == modeDedupRunning:
		body = m.loadingView("Hunting duplicates in " + sanitize(shortPath(m.cwd)) + " …")
	case m.loading:
		body = m.loadingView("Scanning " + sanitize(shortPath(m.cwd)) + " …")
	case m.splashInitial && m.sizesPending:
		body = m.loadingView("Sizing folders in " + sanitize(shortPath(m.cwd)) + " …")
	case m.mode == modeDedupResults:
		body = m.viewDedup()
	case m.mode == modeHelp:
		body = m.viewHelp()
	default:
		body = m.viewList()
	}
	lines := make([]string, 0, headerRows+len(body)+footerRows)
	lines = append(lines, m.viewHeader()...)
	lines = append(lines, body...)
	lines = append(lines, m.viewFooter()...)
	// Final safety net: never emit more physical lines than the terminal is
	// tall. bodyRows() floors the body at 3 rows so the list/overlay renderers
	// always have room to draw, which means on a very short terminal (fewer than
	// headerRows+3+footerRows lines) the assembled frame is taller than the
	// screen; trim it so it can't scroll the viewport or corrupt the frame.
	if m.height > 0 && len(lines) > m.height {
		lines = lines[:m.height]
	}
	// Final safety net: guarantee no line — styled header/footer/overlay
	// included — can exceed the terminal width and wrap.
	for i := range lines {
		lines[i] = clip(lines[i], m.width)
	}
	return strings.Join(lines, "\n")
}

func (m Model) viewHeader() []string {
	title := titleStyle.Render(" fkill ")
	right := statsStyle.Render(fmtSize(m.totalSize))
	gap := max(1, m.width-lipgloss.Width(title)-lipgloss.Width(right))
	line1 := title + strings.Repeat(" ", gap) + right

	rawPath := sanitize(shortPath(m.cwd))
	if m.cwd == m.root {
		rawPath += "  (root)"
	}
	line2 := pathStyle.Render(truncate(rawPath, m.width))

	arrow := "↓"
	if !m.sortDesc {
		arrow = "↑"
	}
	raw3 := fmt.Sprintf("%d items · sort: %s %s", len(m.entries), sortLabel(m.sort), arrow)
	if len(m.marked) > 0 {
		raw3 += fmt.Sprintf(" · %d marked", len(m.marked))
	}
	line3 := statsStyle.Render(truncate(raw3, m.width))

	line4 := catStyle.Render(truncate(m.categoryLine(), m.width))
	line5 := dimStyle.Render(strings.Repeat("─", max(1, m.width)))
	return []string{line1, line2, line3, line4, line5}
}

func (m Model) categoryLine() string {
	if len(m.byCat) == 0 {
		return ""
	}
	parts := make([]string, 0, 5)
	for i, c := range m.byCat {
		if i >= 5 {
			break
		}
		parts = append(parts, fmt.Sprintf("%s %s·%d", c.Category, fmtSize(c.Size), c.Count))
	}
	return strings.Join(parts, "   ")
}

func (m Model) viewList() []string {
	rows := m.bodyRows()
	lines := make([]string, 0, rows)
	if len(m.entries) == 0 {
		lines = append(lines, dimStyle.Render("  (empty)"))
	}
	now := time.Now()
	end := min(m.offset+rows, len(m.entries))
	for i := m.offset; i < end; i++ {
		lines = append(lines, m.renderRow(m.entries[i], i == m.cursor, now))
	}
	for len(lines) < rows {
		lines = append(lines, "")
	}
	return lines[:rows]
}

func (m Model) renderRow(e scan.Entry, cursor bool, now time.Time) string {
	mark := " "
	if m.marked[e.Path] {
		mark = "✓"
	}
	sizeStr := "…"
	if e.SizeKnown {
		sizeStr = fmtSize(e.Size)
	}
	age := fmtAge(e.ModTime, now)
	stale := !e.IsDir && int(now.Sub(e.ModTime).Hours()/24) >= m.staleDays

	name := sanitize(e.Name)

	// Too narrow for the full column layout: show just cursor + name, clipped.
	if m.width < rowOverhead+4 {
		line := "  " + truncate(name, max(1, m.width-2))
		if cursor {
			return cursorLineStyle.Render(pad(truncate(line, m.width), m.width))
		}
		return pad(line, m.width)
	}

	nameW := m.width - rowOverhead
	nm := pad(truncate(name, nameW), nameW)
	cat := pad(truncate(e.Category, 11), 11)
	sz := lpad(sizeStr, 9)
	ag := lpad(age, 5)

	if cursor {
		// Pad to width with our own (conservative) width measure and let the
		// style add the highlight; NOT lipgloss's .Width(), which re-measures
		// with a width that can undercount combining marks and overflow the row.
		line := fmt.Sprintf("▸ %s %s %s %s %s", mark, nm, cat, sz, ag)
		return cursorLineStyle.Render(pad(truncate(line, m.width), m.width))
	}
	nmS := nm
	if e.IsDir {
		nmS = dirStyle.Render(nm)
	}
	markS := mark
	if m.marked[e.Path] {
		markS = markStyle.Render(mark)
	}
	agS := dimStyle.Render(ag)
	if stale {
		agS = staleStyle.Render(ag)
	}
	return fmt.Sprintf("  %s %s %s %s %s", markS, nmS, catStyle.Render(cat), sizeStyle.Render(sz), agS)
}

func (m Model) viewConfirm() []string {
	rows := m.bodyRows()
	tStyle := okStyle
	if m.confirmDanger {
		tStyle = warnStyle
	}
	out := []string{"", "  " + tStyle.Render(m.confirmTitle), ""}
	for _, l := range m.confirmLines {
		out = append(out, "  "+truncate(l, max(1, m.width-4)))
	}
	out = append(out, "", "  "+okStyle.Render("[y] confirm")+"    "+errStyle.Render("[n] cancel"))
	return fitRows(out, rows)
}

func (m Model) viewDedup() []string {
	rows := m.bodyRows()
	var totalWasted int64
	for _, g := range m.dupGroups {
		totalWasted += g.Wasted()
	}
	out := []string{
		statsStyle.Render(fmt.Sprintf(" %d duplicate group(s) · %s reclaimable", len(m.dupGroups), fmtSize(totalWasted))),
		"",
	}
	listRows := max(1, rows-2)
	start := 0
	if m.dupCursor >= listRows {
		start = m.dupCursor - listRows + 1
	}
	end := min(start+listRows, len(m.dupGroups))
	for i := start; i < end; i++ {
		g := m.dupGroups[i]
		raw := fmt.Sprintf("%d copies · %s each · wasted %s · %s",
			len(g.Paths), fmtSize(g.Size), fmtSize(g.Wasted()), sanitize(filepath.Base(g.Paths[0])))
		if i == m.dupCursor {
			out = append(out, cursorLineStyle.Render(pad(truncate("▸ "+raw, m.width), m.width)))
		} else {
			out = append(out, "  "+truncate(raw, max(1, m.width-4)))
		}
	}
	return fitRows(out, rows)
}

func (m Model) viewHelp() []string {
	keys := [][2]string{
		{"↑/k ↓/j", "move cursor"},
		{"pgup/pgdn", "page up / down"},
		{"home/end", "jump to top / bottom"},
		{"enter →/l", "open folder"},
		{"⌫ ←/h", "go up a folder"},
		{"space", "mark / unmark item"},
		{"a", "mark all / clear all"},
		{"d", "move marked (or current) to Trash"},
		{"g", "group loose files into type folders"},
		{"u", "undo last grouping in this folder"},
		{"f", "find duplicate files (recursive)"},
		{"s / S", "cycle sort key / reverse order"},
		{".", "toggle hidden files (dotfiles)"},
		{"r", "rescan current folder"},
		{"? / esc", "close this help"},
		{"q", "quit"},
	}
	out := []string{"  " + titleStyle.Render(" Keys "), ""}
	for _, k := range keys {
		out = append(out, "  "+pad(k[0], 12)+dimStyle.Render(k[1]))
	}
	return fitRows(out, m.bodyRows())
}

func (m Model) viewFooter() []string {
	var raw string
	style := dimStyle
	switch {
	case m.statusErr && m.status != "":
		raw, style = "✗ "+m.status, errStyle
	case m.status != "":
		raw, style = m.status, okStyle
	case m.sizesPending:
		raw = "⋯ calculating folder sizes…"
	}
	statusLine := style.Render(truncate(raw, max(1, m.width)))
	hints := footerStyle.Render(truncate(m.footerHints(), max(1, m.width)))
	return []string{statusLine, hints}
}

func (m Model) footerHints() string {
	switch m.mode {
	case modeConfirm:
		return "y confirm · n cancel"
	case modeDedupResults:
		return "↑↓ navigate · d trash extras (keep 1) · esc back · q quit"
	case modeDedupRunning:
		return "scanning… · esc cancel"
	case modeHelp:
		return "any key to close"
	default:
		return "↑↓ move · space mark · a all · enter open · ⌫ up · d trash · g group · u undo · f dupes · s sort · . hidden · r rescan · ? help · q quit"
	}
}

// loadingView renders the splash: the FKILL ASCII banner (when it fits) with a
// tagline and a spinner line, vertically centered in the body.
func (m Model) loadingView(subtitle string) []string {
	rows := m.bodyRows()
	out := make([]string, rows)
	var block []string
	if m.width >= bannerWidth+2 && rows >= len(bannerLines)+4 {
		leftPad := strings.Repeat(" ", (m.width-bannerWidth)/2)
		for _, l := range bannerLines {
			block = append(block, clip(leftPad+bannerStyle.Render(l), m.width))
		}
		block = append(block, "", centerLine(taglineStyle.Render("folder cleanup, npkill-style"), m.width))
	}
	block = append(block, "", centerLine(m.spinner.View()+" "+subtitle, m.width))

	top := max(0, (rows-len(block))/2)
	for i, l := range block {
		if r := top + i; r >= 0 && r < rows {
			out[r] = l
		}
	}
	return out
}

// centerLine horizontally centers a (possibly styled) line within width w.
func centerLine(s string, w int) string {
	if pad := (w - lipgloss.Width(s)) / 2; pad > 0 {
		return clip(strings.Repeat(" ", pad)+s, w)
	}
	return clip(s, w)
}

// ---- confirm-dialog preview builders ----------------------------------------

func trashPreviewLines(m Model, targets []string) []string {
	byPath := make(map[string]scan.Entry, len(m.all))
	for _, e := range m.all {
		byPath[e.Path] = e
	}
	var total int64
	unsized := 0
	lines := make([]string, 0, len(targets)+1)
	for i, p := range targets {
		if e, ok := byPath[p]; ok {
			if e.SizeKnown {
				total += e.Size
			} else {
				unsized++
			}
		}
		if i < 12 {
			lines = append(lines, sanitize(filepath.Base(p)))
		}
	}
	if len(targets) > 12 {
		lines = append(lines, fmt.Sprintf("…and %d more", len(targets)-12))
	}
	head := fmt.Sprintf("~%s → macOS Trash (recoverable from Finder)", fmtSize(total))
	if unsized > 0 {
		// Don't understate a destructive prompt as "~0B" while du is still
		// running — say what we don't know yet.
		head = fmt.Sprintf("≥%s (%d folder(s) not yet sized) → macOS Trash (recoverable from Finder)", fmtSize(total), unsized)
	}
	return append([]string{head, ""}, lines...)
}

func groupPreviewLines(p fsops.GroupPlan) []string {
	lines := []string{fmt.Sprintf("%d file(s) → type folders  (%d left in place)", len(p.Moves), p.Skipped), ""}
	cats := make([]string, 0, len(p.ByCat))
	for c := range p.ByCat {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	for _, c := range cats {
		lines = append(lines, fmt.Sprintf("%-11s %d", c, p.ByCat[c]))
	}
	lines = append(lines, "", "A .fkill-manifest file is written so you can undo (u).")
	return lines
}

// ---- formatting helpers -----------------------------------------------------

func fitRows(lines []string, rows int) []string {
	for len(lines) < rows {
		lines = append(lines, "")
	}
	return lines[:rows]
}

func sortLabel(k sortKey) string {
	switch k {
	case sortSize:
		return "size"
	case sortName:
		return "name"
	case sortModified:
		return "date"
	case sortCategory:
		return "type"
	}
	return "?"
}

func fmtSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%c", float64(b)/float64(div), "KMGTPE"[exp])
}

func fmtAge(t, now time.Time) string {
	days := int(now.Sub(t).Hours() / 24)
	switch {
	case days < 0:
		return "future"
	case days < 1:
		return "today"
	case days < 30:
		return fmt.Sprintf("%dd", days)
	case days < 365:
		return fmt.Sprintf("%dmo", days/30)
	default:
		return fmt.Sprintf("%dy", days/365)
	}
}

func shortPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home) {
		return "~" + p[len(home):]
	}
	return p
}

// dispWidth is a deliberately CONSERVATIVE display-width estimate for PLAIN
// (unstyled) text. It counts every rune as at least one cell — even combining
// marks and zero-width runes that go-runewidth would call width 0. Terminals
// that render such marks as visible cells would otherwise make a line wider
// than we measured, causing it to wrap and corrupt the whole frame. Over-
// counting only ever truncates a name slightly early; it never lets a row
// overflow the terminal width. (Do not call this on strings containing ANSI
// escapes — use lipgloss.Width for styled strings.)
func dispWidth(s string) int {
	w := 0
	for _, r := range s {
		c := runewidth.RuneWidth(r)
		if c < 1 {
			c = 1
		}
		w += c
	}
	return w
}

// sanitize makes an arbitrary filename safe to print on a single TUI row:
// tabs/newlines become spaces, zero-width and bidi/line-separator controls are
// dropped, and other control characters become a visible dot. Without this a
// filename containing a literal newline would inject extra physical lines and
// shred the layout.
func sanitize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == 0x09 || r == 0x0A || r == 0x0B || r == 0x0C || r == 0x0D:
			b.WriteRune(0x20) // tab/newline/CR/etc -> space
		case isLayoutBreaking(r):
			// zero-width / bidi / line separators -> drop
		case unicode.IsControl(r):
			b.WriteRune(0x00B7) // other controls -> middle dot
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isLayoutBreaking reports runes that are invisible or reorder text and so
// wreck a single-line layout: zero-width chars, BOM, bidi marks/overrides,
// and Unicode line/paragraph separators.
func isLayoutBreaking(r rune) bool {
	switch r {
	case 0x200B, 0x200C, 0x200D, 0xFEFF, // ZWSP, ZWNJ, ZWJ, BOM
		0x200E, 0x200F, // LRM, RLM
		0x2028, 0x2029, // line / paragraph separator
		0x202A, 0x202B, 0x202C, 0x202D, 0x202E: // bidi embeddings/overrides
		return true
	}
	return false
}

func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if dispWidth(s) <= w {
		return s
	}
	if w == 1 {
		return "…"
	}
	r := []rune(s)
	for len(r) > 0 && dispWidth(string(r)) > w-1 { // leave a cell for the ellipsis
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

// clip hard-limits a possibly-styled line to w display cells (ANSI-aware).
func clip(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

func pad(s string, w int) string {
	if d := w - dispWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func lpad(s string, w int) string {
	if d := w - dispWidth(s); d > 0 {
		return strings.Repeat(" ", d) + s
	}
	return s
}
