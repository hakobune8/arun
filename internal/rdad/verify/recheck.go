package verify

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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
	prior, err := ReadReceipt(ctx, evidenceDir, approved, in)
	if err != nil {
		return err
	}
	if prior.ManifestSHA256 != expectedSHA || prior.Status != Pass ||
		prior.Manifest.Request != in || prior.Manifest.ContractSHA256 != contractHash ||
		prior.Manifest.TargetOS != c.TargetOS || prior.Manifest.ActualOS != c.TargetOS ||
		len(prior.Manifest.Conditions) != len(c.Conditions) {
		return errors.New("prerequisite verification is unavailable or differs")
	}
	for i, condition := range c.Conditions {
		row := &prior.Manifest.Conditions[i]
		if row.Status != Pass || row.ID != condition.ID || row.Path != condition.Path ||
			!MatchesPassed(condition, row) {
			return errors.New("prerequisite artifact does not satisfy the approved condition")
		}
	}
	return ctx.Err()
}

// ReadReceipt only opens the recorded terminal result for this operation. It
// can be used to recover worker resources after authority to run has ended.
func ReadReceipt(ctx context.Context, evidenceDir string, approved Contract, req Request) (Result, error) {
	var zero Result
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !identifier.MatchString(req.ExecutionID) || !identifier.MatchString(req.AttemptID) || !gitID.MatchString(req.Commit) {
		return zero, errors.New("invalid verification reference")
	}
	digest, err := ContractDigest(approved)
	if err != nil {
		return zero, err
	}
	for _, dir := range []string{evidenceDir, filepath.Join(evidenceDir, "attempts"), filepath.Join(evidenceDir, "manifests"), filepath.Join(evidenceDir, "blobs")} {
		if err := privateDir(dir); err != nil {
			return zero, err
		}
	}
	key, _ := json.Marshal([2]string{req.ExecutionID, req.AttemptID})
	prior, found, err := (store{dir: evidenceDir}).previous(hash(key))
	if err != nil {
		return zero, err
	}
	if !found {
		return zero, os.ErrNotExist
	}
	if prior.Manifest.Request != req || prior.Manifest.ContractSHA256 != digest {
		return zero, errors.New("verification receipt subject differs")
	}
	return prior, nil
}
