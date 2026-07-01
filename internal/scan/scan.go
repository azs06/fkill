// Package scan reads a directory into a list of entries and computes folder
// sizes. File sizes come from stat (instant); directory sizes come from the
// `du` command (slow on large trees), so callers run the two phases
// separately to keep a UI responsive.
package scan

import (
	"bufio"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Entry is a single item in a directory.
type Entry struct {
	Name      string
	Path      string // absolute
	IsDir     bool
	Size      int64 // bytes; for dirs, valid only once SizeKnown is true
	SizeKnown bool  // dirs start false until ComputeDirSizes fills them in
	ModTime   time.Time
	Category  string
}

// CategoryStat aggregates count and size for one category.
type CategoryStat struct {
	Category string
	Count    int
	Size     int64
}

// ListDir reads the immediate children of dir. File sizes are exact; directory
// sizes are left at 0 with SizeKnown=false (fill them via ComputeDirSizes).
// Symlinks are reported as non-directories and never followed.
func ListDir(dir string) ([]Entry, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(des))
	for _, de := range des {
		info, err := de.Info()
		if err != nil {
			continue // entry vanished between ReadDir and Info; skip it
		}
		isDir := de.IsDir()
		e := Entry{
			Name:     de.Name(),
			Path:     filepath.Join(dir, de.Name()),
			IsDir:    isDir,
			ModTime:  info.ModTime(),
			Category: Categorize(de.Name(), isDir),
		}
		if isDir {
			e.SizeKnown = false
		} else {
			e.Size = info.Size()
			e.SizeKnown = true
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// duBatchBytes caps the combined argument bytes of a single du invocation.
// macOS's ARG_MAX is 1 MiB; one exec over every path at once would fail with
// E2BIG on a large enough directory and return no sizes at all. A var, not a
// const, so tests can shrink it to exercise the batching.
var duBatchBytes = 256 * 1024

// ComputeDirSizes runs `du -sk` over the given absolute paths and returns the
// recursive size in bytes keyed by the exact path passed in. Paths that du
// cannot fully read (permissions) still get their partial total. Paths are
// batched into as few du invocations as ARG_MAX allows, which is far faster
// than walking in Go; if an invocation can't run at all (du missing, exec
// failure) that batch is sized by walking instead of being silently dropped.
// Cancelling ctx stops the work early and returns whatever was computed.
func ComputeDirSizes(ctx context.Context, paths []string) map[string]int64 {
	res := make(map[string]int64, len(paths))
	if len(paths) == 0 {
		return res
	}
	// du's output is line-oriented, so a path containing a newline or carriage
	// return can't be parsed back reliably; size those in Go instead.
	var clean, dirty []string
	for _, p := range paths {
		if strings.ContainsAny(p, "\n\r") {
			dirty = append(dirty, p)
		} else {
			clean = append(clean, p)
		}
	}

	for start := 0; start < len(clean); {
		if ctx.Err() != nil {
			return res
		}
		end, argBytes := start, 0
		for end < len(clean) && (end == start || argBytes+len(clean[end])+1 <= duBatchBytes) {
			argBytes += len(clean[end]) + 1
			end++
		}
		batch := clean[start:end]
		start = end
		// -s: summarize, -k: 1024-byte blocks; -- so no argument can ever be
		// read as a flag. Absolute paths are echoed back verbatim, so we can
		// key the results by them.
		cmd := exec.CommandContext(ctx, "du", append([]string{"-sk", "--"}, batch...)...)
		out, err := cmd.Output() // du exits non-zero on unreadable subdirs but still prints totals for the rest
		if err != nil && len(out) == 0 {
			if ctx.Err() != nil {
				return res
			}
			// du never produced output (not installed, exec failed): size this
			// batch in Go rather than leaving every folder unsized forever.
			for _, p := range batch {
				res[p] = walkSize(p)
			}
			continue
		}
		scanner := bufio.NewScanner(strings.NewReader(string(out)))
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			tab := strings.IndexByte(line, '\t')
			if tab < 0 {
				continue
			}
			kb, err := strconv.ParseInt(strings.TrimSpace(line[:tab]), 10, 64)
			if err != nil {
				continue
			}
			res[line[tab+1:]] = kb * 1024
		}
	}
	for _, p := range dirty {
		if ctx.Err() != nil {
			return res
		}
		res[p] = walkSize(p)
	}
	return res
}

// walkSize sums the size of every regular file under root, using the same
// allocated-blocks semantics as du (st_blocks is always 512-byte units) so
// the two sizing paths agree — otherwise a sparse file, or a directory whose
// name forces the Go path, would report a wildly different size. Used for
// directories whose names du can't round-trip and as the fallback when du
// can't run.
func walkSize(root string) int64 {
	var total int64
	filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, e := d.Info(); e == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				total += st.Blocks * 512
			} else {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}
