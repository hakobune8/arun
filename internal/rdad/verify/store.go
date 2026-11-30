package verify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type store struct {
	minimumFree int64
	dir         string
	limit       int64
	unlock      func()
}

func within(base, name string) bool {
	p, err := filepath.Rel(base, name)
	return err == nil && p != ".." && !strings.HasPrefix(p, ".."+string(os.PathSeparator)) && !filepath.IsAbs(p)
}

func privateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || !protectedfs.Private(path, info) {
		return errors.New("verifier requires a private, dedicated directory")
	}
	return nil
}

func openStore(dir, repo string, limit int64) (store, error) {
	var s store
	if limit <= 0 || limit > DefaultLimit {
		return s, errors.New("invalid verifier store budget")
	}
	if err := privateDir(dir); err != nil {
		return s, err
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return s, err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return s, err
	}
	if within(repo, absolute) || within(absolute, repo) {
		return s, errors.New("repository and evidence directory must be separate")
	}
	for _, part := range strings.Split(filepath.ToSlash(absolute), "/") {
		if strings.EqualFold(part, ".git") {
			return s, errors.New("evidence store must be outside Git metadata")
		}
	}
	// Reject an unrelated nonempty directory before creating any lock or namespace.
	root, err := os.Open(absolute)
	if err != nil {
		return s, err
	}
	entries, err := root.ReadDir(5)
	root.Close()
	if err != nil && err != io.EOF {
		return s, err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case ".writer", "blobs", "manifests", "attempts":
		default:
			return s, errors.New("directory is not a dedicated verifier store")
		}
	}
	s.dir, s.limit = absolute, limit
	unlock, err := lockStore(filepath.Join(absolute, ".writer"))
	if err != nil {
		return s, err
	}
	for _, sub := range []string{"blobs", "manifests", "attempts"} {
		path := filepath.Join(absolute, sub)
		if err = os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			unlock()
			return s, err
		}
		if err = privateDir(path); err != nil {
			unlock()
			return s, err
		}
	}
	if err = syncDir(absolute); err != nil {
		unlock()
		return s, err
	}
	s.unlock = unlock
	return s, nil
}

func readRegular(path string, limit int) ([]byte, error) {
	i, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !i.Mode().IsRegular() || i.Size() > int64(limit) {
		return nil, errors.New("invalid evidence file type or size")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit || int64(len(data)) != i.Size() {
		return nil, errors.New("incomplete evidence read")
	}
	return data, nil
}

// ReadArtifact returns the recorded bytes for a digest from a verified manifest.
func ReadArtifact(evidenceDir, expected string) ([]byte, error) {
	if !digest.MatchString(expected) {
		return nil, errors.New("invalid artifact digest")
	}
	dir := filepath.Join(evidenceDir, "blobs")
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	b, err := readRegular(filepath.Join(dir, expected), maxBlob)
	if err != nil {
		return nil, err
	}
	if hash(b) != expected {
		return nil, errors.New("stored artifact digest mismatch")
	}
	return b, nil
}

func (s store) previous(key string) (Result, bool, error) {
	var r Result
	ptr, err := readRegular(filepath.Join(s.dir, "attempts", key), 64)
	if errors.Is(err, os.ErrNotExist) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	id := string(ptr)
	if !digest.MatchString(id) {
		return r, false, errors.New("invalid verification receipt")
	}
	raw, err := readRegular(filepath.Join(s.dir, "manifests", id+".json"), maxManifest)
	if err != nil {
		return r, false, err
	}
	if hash(raw) != id {
		return r, false, errors.New("stored manifest digest mismatch")
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return r, false, err
	}
	for _, k := range m.Conditions {
		if k.ArtifactSHA256 == "" {
			continue
		}
		if _, err := ReadArtifact(s.dir, k.ArtifactSHA256); err != nil {
			return r, false, err
		}
	}
	for _, output := range m.Outputs {
		if !safePath(output.Path) {
			return r, false, errors.New("invalid build output")
		}
		if _, err := ReadArtifact(s.dir, output.SHA256); err != nil {
			return r, false, err
		}
	}
	return Result{Status: m.Status, Reason: m.Reason, ManifestSHA256: id, Manifest: m}, true, nil
}

type object struct {
	dir, name string
	data      []byte
}

// Byte accounting is serialized across verifier processes. The only mutable
// staging is an unpublished regular temporary file in its destination directory.
func (s store) usage() (size int64, count int, err error) {
	err = filepath.WalkDir(s.dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == s.dir {
			return nil
		}
		rel, err := filepath.Rel(s.dir, path)
		if err != nil {
			return err
		}
		if e.IsDir() {
			if rel != "blobs" && rel != "manifests" && rel != "attempts" {
				return errors.New("unexpected directory in dedicated evidence store")
			}
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || (filepath.Dir(rel) == "." && rel != ".writer") {
			return errors.New("unexpected file in evidence store")
		}
		// Partial staged writes count against the budget until a matching cleanup plan is applied.
		count++
		size += info.Size()
		if count > 65536 || size > s.limit {
			return errors.New("verifier store capacity reached")
		}
		return nil
	})
	return size, count, err
}

func (s store) publish(key string, blobs map[string][]byte, id string, manifest []byte) error {
	if len(manifest) > maxManifest {
		return errors.New("manifest exceeds verifier bound")
	}
	objects := make([]object, 0, len(blobs)+2)
	for name, data := range blobs {
		objects = append(objects, object{"blobs", name, data})
	}
	objects = append(objects, object{"manifests", id + ".json", manifest}, object{"attempts", key, []byte(id)})
	used, count, err := s.usage()
	if err != nil {
		return err
	}
	pending := make([]object, 0, len(objects))
	for _, o := range objects {
		path := filepath.Join(s.dir, o.dir, o.name)
		data, err := readRegular(path, len(o.data))
		if err == nil {
			if !bytes.Equal(o.data, data) {
				return errors.New("existing immutable evidence differs")
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		count++
		used += int64(len(o.data))
		if used > s.limit || count > 65536 {
			return errors.New("insufficient verifier store capacity")
		}
		pending = append(pending, o)
	}
	if len(pending) > 0 {
		available, err := AvailableBytes(s.dir)
		if err != nil {
			return err
		}
		var bytes int64
		for _, o := range pending {
			bytes += int64(len(o.data))
		}
		if available < bytes || available-bytes < s.minimumFree {
			return errors.New("insufficient free space for complete evidence")
		}
	}
	for _, o := range pending {
		if err := putOnce(filepath.Join(s.dir, o.dir), o.name, o.data); err != nil {
			return err
		}
	}
	return nil
}

func putOnce(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = protectedfs.Publish(tmp, filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("commit evidence object: %w", err)
	}
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(dir)
}

func syncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	} // Windows directory handles do not support File.Sync.
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
