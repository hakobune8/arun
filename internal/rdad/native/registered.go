package native

import (
	"errors"
	"os"
	"path/filepath"
)

// ApplyRegistered runs the deterministic Native editor in a freshly allocated
// scratch tree. The worker command enforces its OS isolation before entry.
func ApplyRegistered(root string, req Request) ([]Edit, error) {
	if err := ValidateInput(req.BaseSHA, req.Edits); err != nil {
		return nil, err
	}
	tree := filepath.Join(root, "files")
	if err := os.Mkdir(tree, 0o700); err != nil {
		return nil, err
	}
	var writes []Edit
	for _, e := range req.Edits {
		if e.Delete {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, e.Path)), 0o700); err != nil {
			return nil, err
		}
		writes = append(writes, e)
	}
	if len(writes) > 0 {
		if err := runApprovedEdits(tree, writes); err != nil {
			return nil, err
		}
	}
	results := make([]Edit, 0, len(req.Edits))
	for _, e := range req.Edits {
		if !e.Delete {
			data, err := readOutput(tree, e)
			if err != nil {
				return nil, err
			}
			e.Content = string(data)
		}
		results = append(results, e)
	}
	if len(results) == 0 {
		return nil, errors.New("empty Native result")
	}
	return results, nil
}
