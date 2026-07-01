package fsops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fkill/internal/scan"
)

// buildFixture creates a temp dir with adversarial contents and returns it.
func buildFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatalf("write %q: %v", name, err)
		}
	}
	write("photo.PNG", "png")                // uppercase ext -> Images
	write("file with spaces (1).pdf", "doc") // spaces + parens -> Documents
	write("الرخصة.pdf", "arabic")            // unicode -> Documents
	write("-leading-dash.zip", "z")          // leading dash -> Archives
	write("README", "noext")                 // no extension -> Other (skip)
	write(".hidden.png", "h")                // dotfile -> skip
	write("already-there.png", "collide")    // collides with Images/already-there.png

	// pre-existing category folder with a file (must survive grouping+undo)
	if err := os.MkdirAll(filepath.Join(dir, scan.CatImages), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(scan.CatImages, "already-there.png"), "orig")

	// an unrelated existing folder that must never be touched
	if err := os.MkdirAll(filepath.Join(dir, "keepme"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join("keepme", "inner.txt"), "x")
	return dir
}

func itemsFrom(t *testing.T, dir string) []FileItem {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var items []FileItem
	for _, de := range des {
		items = append(items, FileItem{
			Path:     filepath.Join(dir, de.Name()),
			Name:     de.Name(),
			Category: scan.Categorize(de.Name(), de.IsDir()),
			IsDir:    de.IsDir(),
		})
	}
	return items
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestPlanGroupExclusions(t *testing.T) {
	dir := buildFixture(t)
	plan := PlanGroup(dir, itemsFrom(t, dir))

	// README (Other), .hidden.png (dotfile), Images/ and keepme/ (dirs) are skipped.
	// Categorizable loose files: photo.PNG, spaces.pdf, arabic.pdf, dash.zip,
	// already-there.png = 5 moves.
	if len(plan.Moves) != 5 {
		t.Fatalf("expected 5 moves, got %d: %+v", len(plan.Moves), plan.Moves)
	}
	if plan.ByCat[scan.CatImages] != 2 || plan.ByCat[scan.CatDocuments] != 2 || plan.ByCat[scan.CatArchives] != 1 {
		t.Fatalf("unexpected category counts: %+v", plan.ByCat)
	}
	// collision: already-there.png must be renamed, not clobber the existing one.
	for _, mv := range plan.Moves {
		if filepath.Base(mv.From) == "already-there.png" {
			if filepath.Base(mv.To) == "already-there.png" {
				t.Fatalf("collision not resolved: %s", mv.To)
			}
		}
	}
}

func TestApplyGroupAndUndo(t *testing.T) {
	dir := buildFixture(t)
	plan := PlanGroup(dir, itemsFrom(t, dir))

	manifest, done, err := ApplyGroup(plan)
	if err != nil {
		t.Fatalf("ApplyGroup: %v", err)
	}
	if done != 5 {
		t.Fatalf("expected 5 moved, got %d", done)
	}
	if manifest == "" || !exists(manifest) {
		t.Fatalf("manifest not written: %q", manifest)
	}

	// Adversarial files landed in their category folders.
	checks := map[string]bool{
		filepath.Join(dir, scan.CatImages, "photo.PNG"):           true,
		filepath.Join(dir, scan.CatDocuments, "الرخصة.pdf"):       true,
		filepath.Join(dir, scan.CatArchives, "-leading-dash.zip"): true,
		filepath.Join(dir, scan.CatImages, "already-there.png"):   true, // the original
	}
	for p := range checks {
		if !exists(p) {
			t.Errorf("expected to exist after group: %s", p)
		}
	}
	// Untouched things.
	if !exists(filepath.Join(dir, "README")) {
		t.Error("README (Other) should be left in place")
	}
	if !exists(filepath.Join(dir, ".hidden.png")) {
		t.Error("dotfile should be left in place")
	}
	if !exists(filepath.Join(dir, "keepme", "inner.txt")) {
		t.Error("unrelated folder must be untouched")
	}
	// The original Images/already-there.png must still hold its original content.
	if b, _ := os.ReadFile(filepath.Join(dir, scan.CatImages, "already-there.png")); string(b) != "orig" {
		t.Errorf("collision clobbered the original file, content=%q", string(b))
	}

	// Undo restores loose files and removes the manifest.
	n, pending, err := Undo(manifest)
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if n != 5 || pending != 0 {
		t.Fatalf("expected 5 undone / 0 pending, got %d / %d", n, pending)
	}
	if exists(manifest) {
		t.Error("manifest should be deleted after undo")
	}
	for _, name := range []string{"photo.PNG", "الرخصة.pdf", "-leading-dash.zip", "file with spaces (1).pdf"} {
		if !exists(filepath.Join(dir, name)) {
			t.Errorf("loose file not restored by undo: %s", name)
		}
	}
	// Images/ had a pre-existing file, so undo must NOT delete it.
	if !exists(filepath.Join(dir, scan.CatImages, "already-there.png")) {
		t.Error("pre-existing Images/already-there.png disappeared after undo")
	}
	// Archives/ was created solely by grouping and is now empty -> removed.
	if exists(filepath.Join(dir, scan.CatArchives)) {
		t.Error("empty Archives/ should be cleaned up by undo")
	}
}

// TestUndoPreservesRecordForSkippedMove covers the confirmed data-safety bug:
// if a move can't be reversed (its original path got re-occupied), Undo must
// keep the manifest so the grouped file is never orphaned without an undo path.
func TestUndoPreservesRecordForSkippedMove(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.pdf", "1")
	write("b.pdf", "2")

	manifest, done, err := ApplyGroup(PlanGroup(dir, itemsFrom(t, dir)))
	if err != nil || done != 2 {
		t.Fatalf("ApplyGroup: done=%d err=%v", done, err)
	}
	// Re-download a same-named file so a.pdf's origin is occupied again.
	write("a.pdf", "new-download")

	n, pending, err := Undo(manifest)
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if n != 1 || pending != 1 {
		t.Fatalf("expected only b reversed and a pending, got %d / %d", n, pending)
	}
	if !exists(manifest) {
		t.Fatal("BUG: manifest deleted despite a skipped move — grouped a.pdf is now orphaned")
	}
	if !exists(filepath.Join(dir, scan.CatDocuments, "a.pdf")) {
		t.Fatal("grouped a.pdf should still be present")
	}
	var man Manifest
	data, _ := os.ReadFile(manifest)
	if err := json.Unmarshal(data, &man); err != nil {
		t.Fatal(err)
	}
	if len(man.Moves) != 1 {
		t.Fatalf("manifest should retain 1 pending move, got %d", len(man.Moves))
	}
	// Clear the re-occupier; a second undo should now finish and delete the manifest.
	os.Remove(filepath.Join(dir, "a.pdf"))
	if n2, _, _ := Undo(manifest); n2 != 1 {
		t.Fatalf("second undo should restore a.pdf, got %d", n2)
	}
	if exists(manifest) {
		t.Error("manifest should be removed once every move is reversed")
	}
}

// TestUndoKeepsUserCreatedCategoryFolder covers finding #7: undo must not delete
// a category-named folder the user created themselves (only ones it created).
func TestUndoKeepsUserCreatedCategoryFolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, scan.CatDocuments), 0o755); err != nil {
		t.Fatal(err) // user pre-created this, empty
	}
	if err := os.WriteFile(filepath.Join(dir, "a.pdf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, _, err := ApplyGroup(PlanGroup(dir, itemsFrom(t, dir)))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Undo(manifest); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dir, scan.CatDocuments)) {
		t.Error("undo deleted a user-created category folder")
	}
	if !exists(filepath.Join(dir, "a.pdf")) {
		t.Error("a.pdf not restored")
	}
}

// TestCopyThenRemoveRejectsDirectory covers finding #4: the cross-filesystem
// fallback handles regular files only, so a directory must be refused loudly
// rather than turned into a broken zero-length "file" at the destination.
func TestCopyThenRemoveRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "srcdir")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "dstdir")
	err := copyThenRemove(src, dst)
	if err == nil {
		t.Fatal("expected copyThenRemove to reject a directory")
	}
	// Assert the guard's specific message: without it, a directory read still
	// errors (EISDIR) but with a cryptic message, and only after briefly
	// creating dst. The explicit guard is what makes this a clean rejection.
	if !strings.Contains(err.Error(), "cannot move directory") {
		t.Errorf("expected the directory guard's message, got: %v", err)
	}
	if exists(dst) {
		t.Errorf("a broken destination was created at %s", dst)
	}
	if !exists(src) {
		t.Errorf("source directory should be left in place: %s", src)
	}
}

// TestApplyGroupNeverOverwrites covers the plan→apply race: a file that
// appears at a planned destination after planning (a download landing in
// Documents/, a sync client, another process) must not be clobbered by the
// grouping move — the incoming file gets a fresh " (n)" name instead, and the
// manifest records where it actually went.
func TestApplyGroupNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.pdf"), []byte("grouped"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := PlanGroup(dir, itemsFrom(t, dir))
	if len(plan.Moves) != 1 {
		t.Fatalf("expected 1 move, got %+v", plan.Moves)
	}
	// Between plan and apply, someone else creates the planned destination.
	if err := os.MkdirAll(filepath.Join(dir, scan.CatDocuments), 0o755); err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(dir, scan.CatDocuments, "report.pdf")
	if err := os.WriteFile(precious, []byte("PRECIOUS-FINAL"), 0o644); err != nil {
		t.Fatal(err)
	}

	manifest, done, err := ApplyGroup(plan)
	if err != nil || done != 1 {
		t.Fatalf("ApplyGroup: done=%d err=%v", done, err)
	}
	if b, _ := os.ReadFile(precious); string(b) != "PRECIOUS-FINAL" {
		t.Fatalf("DATA LOSS: pre-existing destination overwritten, content=%q", b)
	}
	renamed := filepath.Join(dir, scan.CatDocuments, "report (1).pdf")
	if b, _ := os.ReadFile(renamed); string(b) != "grouped" {
		t.Fatalf("grouped file not at the collision-avoiding name: %q", b)
	}
	// The manifest must record the ACTUAL destination so undo works.
	var man Manifest
	data, _ := os.ReadFile(manifest)
	if err := json.Unmarshal(data, &man); err != nil {
		t.Fatal(err)
	}
	if len(man.Moves) != 1 || man.Moves[0].To != renamed {
		t.Fatalf("manifest records planned, not actual, destination: %+v", man.Moves)
	}
	if n, pending, err := Undo(manifest); n != 1 || pending != 0 || err != nil {
		t.Fatalf("undo after retarget: n=%d pending=%d err=%v", n, pending, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "report.pdf")); string(b) != "grouped" {
		t.Fatal("retargeted move not restored by undo")
	}
}

// TestUniqueTargetCaseFold covers the case-insensitive-volume collision: two
// planned targets differing only in letter case resolve to ONE physical file
// on a default (case-insensitive) macOS volume, so the plan must not hand out
// both names.
func TestUniqueTargetCaseFold(t *testing.T) {
	dir := t.TempDir()
	taken := map[string]bool{}
	first := uniqueTarget(dir, "A.jpg", taken)
	second := uniqueTarget(dir, "a.jpg", taken)
	if strings.EqualFold(first, second) {
		t.Fatalf("planned two case-colliding targets: %q and %q", first, second)
	}
}

// TestUndoResolvesNeverExecutedMove covers the crash-safety manifest: the
// manifest is written before the moves run, so after a crash it can contain
// moves that never happened (destination missing, source still in place).
// Undo must treat those as resolved no-ops — not keep them pending forever.
func TestUndoResolvesNeverExecutedMove(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.pdf")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	man := Manifest{Dir: dir, Moves: []Move{{From: src, To: filepath.Join(dir, scan.CatDocuments, "a.pdf")}}}
	data, err := json.Marshal(man)
	if err != nil {
		t.Fatal(err)
	}
	mp := filepath.Join(dir, ".fkill-manifest-0000000000000000001.json")
	if err := os.WriteFile(mp, data, 0o644); err != nil {
		t.Fatal(err)
	}
	n, pending, err := Undo(mp)
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if n != 0 || pending != 0 {
		t.Fatalf("never-executed move should resolve as a no-op, got n=%d pending=%d", n, pending)
	}
	if exists(mp) {
		t.Error("manifest with nothing left to do should be deleted")
	}
	if !exists(src) {
		t.Error("source file must be untouched")
	}
}

func TestTrashAdversarialNames(t *testing.T) {
	if !TrashAvailable() {
		t.Skip("/usr/bin/trash not available")
	}
	dir := t.TempDir()
	names := []string{"-dash.zip", "الملف.pdf", "with space.txt"}
	var paths []string
	for _, n := range names {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	if err := Trash(paths); err != nil {
		t.Fatalf("Trash: %v", err)
	}
	for _, p := range paths {
		if exists(p) {
			t.Errorf("not trashed: %s", p)
		}
	}
}
