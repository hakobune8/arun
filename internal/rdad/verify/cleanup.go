package verify

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type TemporaryObject struct {
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	Modified int64  `json:"modified"`
}

type CleanupResult struct {
	Plan        string            `json:"plan"`
	Temporary   []TemporaryObject `json:"temporary"`
	Reclaimable int64             `json:"reclaimable"`
	Removed     int64             `json:"removed"`
	FreeChange  int64             `json:"freeChange"`
}

var ErrCleanupChanged = errors.New("evidence cleanup plan changed")

// Cleanup considers only uncommitted, reproducible staging files. All content-
// addressed blobs, manifests, and attempt pointers (including failed and
// incomplete windows) are retained. Apply requires the preceding dry-run digest.
func Cleanup(dir, plan string) (CleanupResult, error) {
	out := CleanupResult{Temporary: []TemporaryObject{}}
	if err := privateDir(dir); err != nil {
		return out, err
	}
	unlock, err := lockStore(filepath.Join(dir, ".writer"))
	if err != nil {
		return out, err
	}
	defer unlock()
	for _, part := range []string{"blobs", "manifests", "attempts"} {
		sub := filepath.Join(dir, part)
		if err := privateDir(sub); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return out, err
		}
		entries, err := os.ReadDir(sub)
		if err != nil {
			return out, err
		}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), ".pending-") {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return out, err
			}
			if !info.Mode().IsRegular() {
				return out, errors.New("unexpected staging entry")
			}
			out.Temporary = append(out.Temporary, TemporaryObject{filepath.Join(part, entry.Name()), info.Size(), info.ModTime().UnixNano()})
			out.Reclaimable += info.Size()
		}
	}
	sort.Slice(out.Temporary, func(i, j int) bool { return out.Temporary[i].Path < out.Temporary[j].Path })
	b, err := json.Marshal(out.Temporary)
	if err != nil {
		return out, err
	}
	out.Plan = hash(b)
	if plan == "" {
		return out, nil
	}
	if plan != out.Plan {
		return out, ErrCleanupChanged
	}
	before, err := AvailableBytes(dir)
	if err != nil {
		return out, err
	}
	for _, t := range out.Temporary {
		if err := os.Remove(filepath.Join(dir, t.Path)); err != nil {
			return out, err
		}
		out.Removed += t.Bytes
	}
	after, err := AvailableBytes(dir)
	out.FreeChange = after - before
	return out, err
}
