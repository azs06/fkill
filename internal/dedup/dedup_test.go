package dedup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindDuplicates(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, data string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Two identical files (same content) across different subfolders.
	write("a/one.txt", "identical-content-xyz")
	write("b/deep/two.txt", "identical-content-xyz")
	// Same size but different content -> hashed, but NOT a duplicate.
	write("c/almost.txt", "identical-content-ZZZ")
	// Unique file.
	write("d/unique.txt", "totally different length here")
	// Empty files are ignored even though they share size 0.
	write("e/empty1", "")
	write("e/empty2", "")

	groups, err := Find(dir, nil)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(groups) != 1 {
		t.Fatalf("expected exactly 1 duplicate group, got %d: %+v", len(groups), groups)
	}
	g := groups[0]
	if len(g.Paths) != 2 {
		t.Fatalf("expected 2 paths in group, got %d", len(g.Paths))
	}
	if g.Wasted() != int64(len("identical-content-xyz")) {
		t.Errorf("unexpected wasted bytes: %d", g.Wasted())
	}
}

// TestHardLinksNotReportedAsDuplicates covers the confirmed bug: two names for
// the same inode are one file, not a reclaimable duplicate.
func TestHardLinksNotReportedAsDuplicates(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "orig.bin")
	if err := os.WriteFile(orig, []byte("same-content-abcdefghij"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(orig, filepath.Join(dir, "hardlink.bin")); err != nil {
		t.Skip("hard links unsupported here: " + err.Error())
	}
	// A genuine duplicate pair (distinct inodes, identical bytes) of a different size.
	if err := os.WriteFile(filepath.Join(dir, "dupA.txt"), []byte("real-dup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dupB.txt"), []byte("real-dup"), 0o644); err != nil {
		t.Fatal(err)
	}

	groups, err := Find(dir, nil)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(groups) != 1 {
		t.Fatalf("expected exactly 1 group (the real dup), got %d: %+v", len(groups), groups)
	}
	for _, p := range groups[0].Paths {
		if b := filepath.Base(p); b == "orig.bin" || b == "hardlink.bin" {
			t.Errorf("hard link reported as duplicate: %v", groups[0].Paths)
		}
	}
}
