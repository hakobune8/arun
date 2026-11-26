package verify

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
)

type buildReceipt struct {
	Commit         string   `json:"commit"`
	ContractSHA256 string   `json:"contractSHA256"`
	Outputs        []Output `json:"outputs"`
}

// The independent local build publisher owns this directory. It writes blobs by
// digest, then atomically replaces the receipt for the commit. Publication is
// outside the worker and decision HTTP interfaces.
func readOutputs(dir, commit, contractSHA string, c Contract, remaining int) ([]Output, map[string][]byte, error) {
	if !filepath.IsAbs(dir) || !gitID.MatchString(commit) {
		return nil, nil, errors.New("invalid build output source")
	}
	if err := privateDir(dir); err != nil {
		return nil, nil, err
	}
	if err := privateDir(filepath.Join(dir, "blobs")); err != nil {
		return nil, nil, err
	}
	raw, err := readRegular(filepath.Join(dir, commit+".json"), maxManifest)
	if err != nil {
		return nil, nil, errors.New("independent build receipt unavailable")
	}
	var receipt buildReceipt
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&receipt); err != nil || d.Decode(&struct{}{}) != io.EOF ||
		receipt.Commit != commit || receipt.ContractSHA256 != contractSHA ||
		len(receipt.Outputs) == 0 || len(receipt.Outputs) > 32 {
		return nil, nil, errors.New("build receipt does not bind the candidate and contract")
	}
	used := map[string]bool{}
	for _, condition := range c.Conditions {
		if condition.VerifierSHA256 == "" {
			used[condition.Path] = true
		}
	}
	blobs := make(map[string][]byte)
	for _, o := range receipt.Outputs {
		if !safePath(o.Path) || used[o.Path] || !digest.MatchString(o.SHA256) {
			return nil, nil, errors.New("invalid or duplicate build output")
		}
		used[o.Path] = true
		b, err := readRegular(filepath.Join(dir, "blobs", o.SHA256), min(maxBlob, remaining))
		if err != nil || hash(b) != o.SHA256 {
			return nil, nil, errors.New("independent build output unavailable or corrupt")
		}
		remaining -= len(b)
		blobs[o.SHA256] = b
	}
	sort.Slice(receipt.Outputs, func(i, j int) bool { return receipt.Outputs[i].Path < receipt.Outputs[j].Path })
	return receipt.Outputs, blobs, nil
}

// OutputReceiptDigest identifies an available protected publication for a waiting
// verification. RunWithPolicy rechecks the receipt and every blob before use.
func OutputReceiptDigest(dir string, c Contract, req Request) (string, error) {
	if dir == "" {
		return "", nil
	}
	if !gitID.MatchString(req.Commit) {
		return "", errors.New("invalid output subject")
	}
	if err := privateDir(dir); err != nil {
		return "", err
	}
	raw, err := readRegular(filepath.Join(dir, req.Commit+".json"), maxManifest)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var receipt buildReceipt
	id, err := ContractDigest(c)
	if err != nil {
		return "", err
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.Commit != req.Commit || receipt.ContractSHA256 != id {
		return "", nil
	}
	return hash(raw), nil
}
