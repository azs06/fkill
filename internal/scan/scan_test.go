package scan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCategorize(t *testing.T) {
	cases := []struct {
		name  string
		isDir bool
		want  string
	}{
		{"a.PNG", false, CatImages}, // case-insensitive extension
		{"report.pdf", false, CatDocuments},
		{"archive.tar.gz", false, CatArchives},
		{"installer.dmg", false, CatInstallers},
		{"main.go", false, CatCode},
		{"data.csv", false, CatData},
		{"README", false, CatOther}, // no extension
		{"weird.xyzzy", false, CatOther},
		{"somefolder", true, CatFolder},
		{".md", false, CatOther},   // dotfile whose whole name is a known extension
		{".json", false, CatOther}, // ditto — hidden config, not Code
		{".gitignore", false, CatOther},
	}
	for _, c := range cases {
		if got := Categorize(c.name, c.isDir); got != c.want {
			t.Errorf("Categorize(%q, %v) = %q, want %q", c.name, c.isDir, got, c.want)
		}
	}
}

func TestListDirAndSizes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "inner.bin"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := ListDir(dir)
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	var fileE, dirE *Entry
	for i := range entries {
		if entries[i].IsDir {
			dirE = &entries[i]
		} else {
			fileE = &entries[i]
		}
	}
	if fileE == nil || !fileE.SizeKnown || fileE.Size != 5 {
		t.Fatalf("file entry wrong: %+v", fileE)
	}
	if dirE == nil || dirE.SizeKnown {
		t.Fatalf("dir size should be unknown before ComputeDirSizes: %+v", dirE)
	}

	sizes := ComputeDirSizes(context.Background(), []string{dirE.Path})
	got, ok := sizes[dirE.Path]
	if !ok || got < 4096 {
		t.Fatalf("ComputeDirSizes gave %d (ok=%v), want >= 4096", got, ok)
	}
}

// TestComputeDirSizesBatching forces one path per du invocation to prove that
// batching (the guard against E2BIG on huge directories, where a single exec
// over every path would fail and silently size nothing) covers every path.
func TestComputeDirSizesBatching(t *testing.T) {
	old := duBatchBytes
	duBatchBytes = 1
	defer func() { duBatchBytes = old }()

	dir := t.TempDir()
	var paths []string
	for i := 0; i < 3; i++ {
		sub := filepath.Join(dir, fmt.Sprintf("sub%d", i))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "f.bin"), make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, sub)
	}
	sizes := ComputeDirSizes(context.Background(), paths)
	for _, p := range paths {
		if sizes[p] < 4096 {
			t.Errorf("batched size for %s = %d, want >= 4096", p, sizes[p])
		}
	}
}

// TestComputeDirSizesCancel: a cancelled context must stop the work rather
// than hang or fall back to walking every batch.
func TestComputeDirSizesCancel(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sizes := ComputeDirSizes(ctx, []string{sub})
	if len(sizes) != 0 {
		t.Errorf("cancelled scan should return no sizes, got %v", sizes)
	}
}

// TestComputeDirSizesNewlineName covers finding #4: a directory whose name
// contains a newline can't be parsed from du's line output, so it's sized in Go.
func TestComputeDirSizesNewlineName(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "weird\nname")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Skip("cannot create newline-named dir: " + err.Error())
	}
	if err := os.WriteFile(filepath.Join(sub, "f.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	sizes := ComputeDirSizes(context.Background(), []string{sub})
	if got := sizes[sub]; got < 2048 {
		t.Fatalf("newline-named dir size = %d, want >= 2048", got)
	}
}
