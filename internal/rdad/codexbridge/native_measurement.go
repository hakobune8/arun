package codexbridge

import (
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/hakobune8/arun/internal/rdad"
)

// CheckNativeMeasurement reopens the original observation before settling
// a remote Native attempt, including when the controller has restarted.
func CheckNativeMeasurement(exchange string, job *rdad.Dispatch, jobSHA, observationSHA string) error {
	id := job.Request.ExecutionID
	if !executionID.MatchString(id) || !validDigest(observationSHA) {
		return errors.New("invalid Native measurement reference")
	}
	state := filepath.Join(exchange, "broker", id)
	for _, dir := range []string{filepath.Dir(state), state} {
		if err := privateDir(dir); err != nil {
			return err
		}
	}
	raw, err := readRecord(filepath.Join(state, "observation.json"))
	if err != nil {
		return err
	}
	var saved savedOutput
	if digest(raw) != observationSHA || json.Unmarshal(raw, &saved) != nil || saved.ReceivedAt.IsZero() {
		return errors.New("native observation changed")
	}
	return validateNative(job, jobSHA, &saved.Output)
}
