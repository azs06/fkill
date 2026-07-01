// Package fsops performs the destructive/mutating filesystem operations:
// moving to the macOS Trash, grouping loose files into type folders (with an
// undo manifest), and reversing a grouping.
//
// Safety rules enforced here:
//   - Trash is invoked with an argument slice of absolute paths, never a shell
//     string, so filenames with spaces, unicode, quotes, or a leading '-' can
//     never be word-split or mistaken for flags.
//   - Grouping and undo never overwrite an existing destination: moves use an
//     atomic no-replace rename (RENAME_EXCL), so a file that appears at a
//     planned target between plan and apply gets a fresh " (n)" name instead
//     of being clobbered. Only loose, categorizable files are touched —
//     existing folders and unknown types are left in place.
//   - Every grouping writes a manifest BEFORE moving anything so it can be
//     undone even if the process dies mid-run.
package fsops

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"fkill/internal/scan"
)

const trashBin = "/usr/bin/trash"

// TrashAvailable reports whether the macOS trash CLI is present.
func TrashAvailable() bool {
	info, err := os.Stat(trashBin)
	return err == nil && !info.IsDir()
}

// Trash moves the given paths to the macOS Trash (recoverable from Finder).
func Trash(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if !TrashAvailable() {
		return fmt.Errorf("%s not found (the macOS 'trash' CLI is required)", trashBin)
	}
	abs := make([]string, 0, len(paths))
	for _, p := range paths {
		ap, err := filepath.Abs(p)
		if err != nil {
			ap = p
		}
		abs = append(abs, ap)
	}
	// -v prints each move; absolute paths guarantee a leading '-' name can't be
	// parsed as a flag.
	cmd := exec.Command(trashBin, append([]string{"-v"}, abs...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("trash failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Move records a single file relocation.
type Move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// FileItem is the input to PlanGroup: one candidate loose file.
type FileItem struct {
	Path     string
	Name     string
	Category string
	IsDir    bool
}

// GroupPlan is a dry-run description of a grouping operation.
type GroupPlan struct {
	Dir     string
	Moves   []Move
	ByCat   map[string]int
	Skipped int // items left in place (dirs, dotfiles, or uncategorized)
}

// excludedFromGroup are categories that are never swept into a folder.
var excludedFromGroup = map[string]bool{
	scan.CatOther:  true, // unknown types stay put — don't bury anything
	scan.CatFolder: true, // existing folders are left untouched
}

func groupable(cat, name string, isDir bool) bool {
	if isDir || strings.HasPrefix(name, ".") {
		return false
	}
	return !excludedFromGroup[cat]
}

// PlanGroup builds (but does not execute) a plan to move each loose,
// categorizable file into a <Category>/ subfolder of dir. Name collisions
// (with existing files or with other planned moves) get a " (n)" suffix.
func PlanGroup(dir string, files []FileItem) GroupPlan {
	plan := GroupPlan{Dir: dir, ByCat: map[string]int{}}
	taken := map[string]bool{}
	for _, f := range files {
		if !groupable(f.Category, f.Name, f.IsDir) {
			plan.Skipped++
			continue
		}
		dst := uniqueTarget(filepath.Join(dir, f.Category), f.Name, taken)
		plan.Moves = append(plan.Moves, Move{From: f.Path, To: dst})
		plan.ByCat[f.Category]++
	}
	return plan
}

func uniqueTarget(dir, name string, taken map[string]bool) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	candidate := filepath.Join(dir, name)
	// taken is keyed case-folded: the default macOS volume is case-insensitive,
	// so two planned targets differing only in case resolve to one physical
	// file and the second move would clobber the first.
	for i := 1; taken[strings.ToLower(candidate)] || pathExists(candidate); i++ {
		candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
	}
	taken[strings.ToLower(candidate)] = true
	return candidate
}

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// Manifest records a completed grouping so it can be undone. CreatedDirs are
// the category folders that this grouping actually created (so Undo can clean
// up only its own folders, never one the user made).
type Manifest struct {
	Dir         string    `json:"dir"`
	Timestamp   time.Time `json:"timestamp"`
	Moves       []Move    `json:"moves"`
	CreatedDirs []string  `json:"createdDirs,omitempty"`
}

// ApplyGroup executes the plan. The manifest is written BEFORE any file moves
// (if it can't be written, nothing is moved — and a crash mid-run can never
// leave files relocated with no undo record) and rewritten afterwards with
// what actually happened. Moves never overwrite an existing destination: if a
// planned target appeared on disk between plan and apply (or collides only
// case-insensitively, which the plan can't always see), a fresh " (n)" name
// is chosen and recorded. On the first hard error it stops, updates the
// manifest to the moves completed so far, and returns that error. Returns the
// manifest path, the number of files moved, and any error.
func ApplyGroup(plan GroupPlan) (string, int, error) {
	if len(plan.Moves) == 0 {
		return "", 0, nil
	}
	// Category folders that don't exist yet are ours to create (and Undo's to
	// remove); compute this up front so it goes in the crash-safety manifest.
	created := map[string]bool{}
	var createdDirs []string
	for _, mv := range plan.Moves {
		dir := filepath.Dir(mv.To)
		if !created[dir] && !pathExists(dir) {
			created[dir] = true
			createdDirs = append(createdDirs, dir)
		}
	}
	path, err := writeManifest(plan.Dir, "", plan.Moves, createdDirs)
	if err != nil {
		return "", 0, fmt.Errorf("could not write the undo manifest, grouping aborted: %w", err)
	}
	var done []Move
	// finish rewrites the manifest to the moves that actually happened
	// (targets may have been renamed around collisions). Undo treats a
	// recorded move whose destination never materialized as a no-op, so even
	// if this rewrite fails the plan manifest already on disk stays usable —
	// but warn, since renamed targets would lose their record.
	finish := func(opErr error) (string, int, error) {
		if len(done) == 0 {
			os.Remove(path) // nothing moved; drop the placeholder manifest
			return "", 0, opErr
		}
		if _, werr := writeManifest(plan.Dir, path, done, createdDirs); werr != nil {
			werr = fmt.Errorf("moved %d file(s) but could not update the undo manifest: %w", len(done), werr)
			return path, len(done), errors.Join(opErr, werr)
		}
		return path, len(done), opErr
	}
	for _, mv := range plan.Moves {
		if err := os.MkdirAll(filepath.Dir(mv.To), 0o755); err != nil {
			return finish(err)
		}
		to := mv.To
		moved := false
		for attempt := 0; attempt < 100; attempt++ {
			err := moveFileNoReplace(mv.From, to)
			if err == nil {
				moved = true
				break
			}
			if !errors.Is(err, os.ErrExist) {
				return finish(err)
			}
			// Destination appeared between plan and apply, or the filesystem
			// resolves a collision the plan missed (case folding, Unicode
			// normalization): pick the next free name and try again.
			to = uniqueTarget(filepath.Dir(mv.To), filepath.Base(mv.From), map[string]bool{})
		}
		if !moved {
			return finish(fmt.Errorf("could not find a free name in %s for %s", filepath.Dir(mv.To), mv.From))
		}
		done = append(done, Move{From: mv.From, To: to})
	}
	return finish(nil)
}

// writeManifest writes (or, given a non-empty path, rewrites in place) a
// grouping manifest and returns its path.
func writeManifest(dir, path string, moves []Move, createdDirs []string) (string, error) {
	man := Manifest{Dir: dir, Timestamp: time.Now(), Moves: moves, CreatedDirs: createdDirs}
	if path == "" {
		// UnixNano keeps a fixed-width, chronologically-sortable filename.
		path = filepath.Join(dir, fmt.Sprintf(".fkill-manifest-%d.json", time.Now().UnixNano()))
	}
	data, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// FindLatestManifest returns the newest grouping manifest in dir, or "".
// It scans entries directly (not filepath.Glob) so directory paths containing
// glob metacharacters like [ ] * ? are handled correctly.
func FindLatestManifest(dir string) (string, error) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	latest := ""
	for _, e := range es {
		n := e.Name()
		// Fixed-width UnixNano names sort chronologically by string compare.
		if strings.HasPrefix(n, ".fkill-manifest-") && strings.HasSuffix(n, ".json") && n > latest {
			latest = n
		}
	}
	if latest == "" {
		return "", nil
	}
	return filepath.Join(dir, latest), nil
}

// Undo reverses the moves in a manifest (To -> From). A recorded move whose
// destination no longer exists is treated as already resolved — the grouping
// may have been interrupted before that move ran (the manifest is written
// up front), or the user removed the file since. A move whose original path
// is occupied is kept as pending so a later Undo can retry it; restores never
// overwrite, so a file appearing at the original path mid-undo also just
// marks that move pending. It removes only the category folders this
// grouping created (and only if now empty). The manifest is deleted only
// when no moves remain pending; otherwise it is rewritten with just the
// still-pending moves — never leaving a grouped file orphaned without an
// undo record. Returns the number of moves reversed and the number still
// pending.
func Undo(manifestPath string) (int, int, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return 0, 0, err
	}
	var man Manifest
	if err := json.Unmarshal(data, &man); err != nil {
		return 0, 0, err
	}
	n := 0
	var pending []Move
	for _, mv := range man.Moves {
		if !pathExists(mv.To) {
			continue // never executed (or since removed): nothing to reverse
		}
		if pathExists(mv.From) {
			pending = append(pending, mv) // original path occupied — keep the record
			continue
		}
		if err := os.MkdirAll(filepath.Dir(mv.From), 0o755); err != nil {
			pending = append(pending, mv)
			continue
		}
		if err := moveFileNoReplace(mv.To, mv.From); err != nil {
			pending = append(pending, mv)
			continue
		}
		n++
	}
	// Remove only folders THIS grouping created, and only if we emptied them.
	for _, d := range man.CreatedDirs {
		if es, err := os.ReadDir(d); err == nil && len(es) == 0 {
			os.Remove(d)
		}
	}
	if len(pending) == 0 {
		os.Remove(manifestPath)
	} else {
		// Shrink the manifest to the moves still awaiting reversal.
		man.Moves = pending
		if data, err := json.MarshalIndent(man, "", "  "); err == nil {
			os.WriteFile(manifestPath, data, 0o644)
		}
	}
	return n, len(pending), nil
}

// moveFileNoReplace is moveFile with no-clobber semantics: it fails with a
// wrapped os.ErrExist instead of silently replacing an existing destination.
// os.Rename follows POSIX and overwrites, which would turn a file appearing
// at the target between plan and apply — or a case-folding collision on the
// (case-insensitive by default) macOS filesystem — into silent data loss.
func moveFileNoReplace(from, to string) error {
	err := unix.RenameatxNp(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_EXCL)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EXDEV) {
		// Filesystem without RENAME_EXCL support (e.g. some network mounts) or
		// a cross-device move: fall back to check-then-move. The cross-device
		// copy creates the destination with O_EXCL, so only the same-device
		// rename below retains a (tiny) race window.
		if pathExists(to) {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EEXIST}
		}
		return moveFile(from, to)
	}
	return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
}

// moveFile renames from->to, falling back to copy+remove across filesystems.
// It is intended for regular files only — grouping and undo never move
// directories — so the cross-filesystem path rejects a directory rather than
// letting the file copy silently mishandle it.
func moveFile(from, to string) error {
	err := os.Rename(from, to)
	if err == nil {
		return nil
	}
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	return copyThenRemove(from, to)
}

func copyThenRemove(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		// A directory can't be moved by copying its bytes; the caller only ever
		// hands moveFile regular files, so this can't happen in normal use — but
		// fail loudly instead of creating a broken zero-length "file" at `to`.
		return fmt.Errorf("cannot move directory across filesystems: %s", from)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(to)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(to) // don't leave a partial copy behind (e.g. ENOSPC at close)
		return err
	}
	os.Chtimes(to, time.Now(), info.ModTime())
	return os.Remove(from)
}
