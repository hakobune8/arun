package verifylink

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

// CheckSignedFailure authenticates a retained receipt without starting work.
func CheckSignedFailure(publicKey string, contract verify.Contract, req verify.Request, raw []byte, digest string) error {
	p, err := authenticateReceipt(publicKey, contract.TargetOS, &Job{Version: Version, Contract: contract, Request: req}, raw)
	if err != nil {
		return err
	}
	r := p.Result
	manifest, err := json.Marshal(r.Manifest)
	sum := sha256.Sum256(manifest)
	if err != nil || r.Status != verify.Fail || r.ManifestSHA256 != digest || hex.EncodeToString(sum[:]) != digest ||
		r.Manifest.ObservedAt.IsZero() || r.Manifest.ExitCode <= 0 {
		return errors.New("signed receipt does not contain the recorded verification failure")
	}
	if !slices.ContainsFunc(r.Manifest.Conditions, func(row verify.ConditionResult) bool {
		return row.Status == verify.Fail && slices.ContainsFunc(contract.Conditions, func(c verify.Condition) bool {
			return row.ID == c.ID && row.Path == c.Path && row.ExpectedSHA256 == c.SHA256 && row.VerifierSHA256 == c.VerifierSHA256
		})
	}) {
		return errors.New("signed receipt has no failed check from the approved contract")
	}
	return nil
}
