// Package dedup finds duplicate files under a directory tree. It groups files
// by size first and only hashes the size-collisions, streaming each file
// through SHA-256 so large files never load fully into memory.
package dedup

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

// DupGroup is a set of >1 files with identical content.
type DupGroup struct {
	Size  int64
	Hash  string
	Paths []string
}

// Progress reports scan/hash progress; callers may pass nil to Find.
type Progress struct {
	Phase  string // "hashing" | "done"
	Hashed int
	ToHash int
}

// Wasted returns the reclaimable bytes for a group (all copies but one).
func (g DupGroup) Wasted() int64 {
	if len(g.Paths) < 2 {
		return 0
	}
	return g.Size * int64(len(g.Paths)-1)
}

// Find walks root recursively and returns duplicate groups sorted by most
// wasted space first. Empty files and non-regular files (symlinks, devices)
// are ignored. progress may be nil.
func Find(root string, progress func(Progress)) ([]DupGroup, error) {
	type sized struct {
		size  int64
		paths []string
	}
	bySize := map[int64][]string{}
	seenInode := map[[2]uint64]bool{}
	var walkErr error
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				walkErr = err // a bad root should surface, not be silently empty
			}
			return nil // skip unreadable descendants
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		// Collapse hard links: the same inode reached through multiple names is
		// ONE file, not a duplicate. Counting it would over-report reclaimable
		// space and offer a "delete" that frees nothing.
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
			if seenInode[key] {
				return nil
			}
			seenInode[key] = true
		}
		bySize[info.Size()] = append(bySize[info.Size()], p)
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	toHash := 0
	var candidates []sized
	for sz, ps := range bySize {
		if len(ps) > 1 {
			candidates = append(candidates, sized{sz, ps})
			toHash += len(ps)
		}
	}
	report := func(hashed int, phase string) {
		if progress != nil {
			progress(Progress{Phase: phase, Hashed: hashed, ToHash: toHash})
		}
	}
	report(0, "hashing")

	var groups []DupGroup
	hashed := 0
	for _, c := range candidates {
		byHash := map[string][]string{}
		for _, p := range c.paths {
			h, err := hashFile(p)
			hashed++
			report(hashed, "hashing")
			if err != nil {
				continue
			}
			byHash[h] = append(byHash[h], p)
		}
		for h, hp := range byHash {
			if len(hp) > 1 {
				sort.Strings(hp)
				// Size comes from the authoritative bySize key, not a re-stat.
				groups = append(groups, DupGroup{Size: c.size, Hash: h, Paths: hp})
			}
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		return groups[i].Wasted() > groups[j].Wasted()
	})
	report(hashed, "done")
	return groups, nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
