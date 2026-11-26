package verify

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
)

// CheckEvidence reopens the exact published verification and its content-addressed
// artifacts. It never creates a replacement receipt when a prerequisite is missing.
func CheckEvidence(ctx context.Context, evidenceDir string, approved Contract, in Request, expectedSHA string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !digest.MatchString(expectedSHA) || !identifier.MatchString(in.ExecutionID) ||
		!identifier.MatchString(in.AttemptID) || !gitID.MatchString(in.Commit) {
		return errors.New("invalid verification reference")
	}
	c, contractHash, err := canonical(approved)
	if err != nil {
		return err
	}
	for _, dir := range []string{evidenceDir, filepath.Join(evidenceDir, "attempts"), filepath.Join(evidenceDir, "manifests"), filepath.Join(evidenceDir, "blobs")} {
		if err := privateDir(dir); err != nil {
			return err
		}
	}
	key, _ := json.Marshal([2]string{in.ExecutionID, in.AttemptID})
	s := store{dir: evidenceDir}
	prior, found, err := s.previous(hash(key))
	if err != nil {
		return err
	}
	if !found || prior.ManifestSHA256 != expectedSHA || prior.Status != Pass ||
		prior.Manifest.Request != in || prior.Manifest.ContractSHA256 != contractHash ||
		prior.Manifest.TargetOS != c.TargetOS || prior.Manifest.ActualOS != c.TargetOS ||
		len(prior.Manifest.Conditions) != len(c.Conditions) {
		return errors.New("prerequisite verification is unavailable or differs")
	}
	for i, condition := range c.Conditions {
		row := prior.Manifest.Conditions[i]
		if row.Status != Pass || row.ID != condition.ID || row.Path != condition.Path ||
			row.ExpectedSHA256 != condition.SHA256 || row.ArtifactSHA256 != condition.SHA256 {
			return errors.New("prerequisite artifact does not satisfy the approved condition")
		}
	}
	return ctx.Err()
}
