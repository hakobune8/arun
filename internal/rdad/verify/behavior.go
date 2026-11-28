package verify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// BehaviorReport is produced by the independent test runner in its protected
// output area. The collector authenticates the producer by filesystem isolation
// and binds this record to the exact test program and checked-out commit.
type BehaviorReport struct {
	ID             string    `json:"id"`
	Commit         string    `json:"commit"`
	ContractSHA256 string    `json:"contractSHA256"`
	VerifierSHA256 string    `json:"verifierSHA256"`
	TargetOS       string    `json:"targetOS"`
	ExitCode       *int      `json:"exitCode"`
	ObservedAt     time.Time `json:"observedAt"`
	Diagnostic     string    `json:"diagnostic,omitempty"`
}

func validCheck(c Condition) bool {
	if c.VerifierSHA256 == "" {
		return digest.MatchString(c.SHA256)
	}
	return c.SHA256 == "" && digest.MatchString(c.VerifierSHA256)
}

func observeCheck(c Condition, outputs []Output, blobs map[string][]byte, commit, contractSHA, target string) (status, artifactSHA, reason string) {
	for _, output := range outputs {
		if output.Path != c.Path {
			continue
		}
		data := blobs[output.SHA256]
		var report BehaviorReport
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if d.Decode(&report) != nil || d.Decode(&struct{}{}) != io.EOF || report.ExitCode == nil ||
			report.ID != c.ID || report.Commit != commit || report.ContractSHA256 != contractSHA ||
			report.TargetOS != target || report.VerifierSHA256 != c.VerifierSHA256 || report.ObservedAt.IsZero() ||
			*report.ExitCode < 0 || *report.ExitCode > 255 {
			return Blocked, output.SHA256, "independent test report is incomplete or bound to a different subject"
		}
		if *report.ExitCode != 0 {
			return Fail, output.SHA256, fmt.Sprintf("independent test exited %d", *report.ExitCode)
		}
		return Pass, output.SHA256, ""
	}
	return Blocked, "", "independent test report unavailable"
}

// MatchesPassed distinguishes a fixed artifact digest from a fixed verifier.
// In both cases the immutable manifest binds the actual bytes that were observed.
func MatchesPassed(c Condition, row *ConditionResult) bool {
	return row.ID == c.ID && row.Path == c.Path && row.Status == Pass && row.ExpectedSHA256 == c.SHA256 &&
		row.VerifierSHA256 == c.VerifierSHA256 && digest.MatchString(row.ArtifactSHA256) &&
		(c.VerifierSHA256 != "" || row.ArtifactSHA256 == c.SHA256)
}
