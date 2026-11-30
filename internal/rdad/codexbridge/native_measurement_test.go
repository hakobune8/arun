package codexbridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeReceiptBindsWorkerAndOutput(t *testing.T) {
	r, job, _ := setupReceiver(t)
	r.Engine = "native"
	job.Engine = "native"
	job.Meter = "files"
	job.Capabilities = []string{"engine:native", "worker:" + r.Worker, "binary:" + r.CLISHA256}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Exchange, "jobs", testID+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	m := Output{Native: &NativeIdentity{Worker: r.Worker, OS: "linux", BinarySHA256: r.CLISHA256}, JobSHA256: digest(raw), ExecutionID: testID, Edits: job.Request.Edits}
	for _, tc := range []string{"worker", "binary", "target", "edit", "generation envelope"} {
		bad := m
		identity := *m.Native
		bad.Native = &identity
		switch tc {
		case "worker":
			bad.Native.Worker = "other"
		case "binary":
			bad.Native.BinarySHA256 = digest([]byte("other"))
		case "target":
			bad.Native.OS = "another"
		case "edit":
			bad.Edits = nil
		case "generation envelope":
			bad.JobSHA256 = digest([]byte("other-generation"))
		}
		if r.validate(&job, digest(raw), &bad) == nil {
			t.Fatalf("accepted mismatch %s", tc)
		}
	}
	gitTest(t, filepath.Dir(r.GitDir), "init", "--bare", "-q", r.GitDir)
	calls := 0
	receipt, err := r.Receive(context.Background(), testID, func(context.Context, []byte) ([]byte, error) { calls++; return json.Marshal(m) })
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Units != 1 || gitTest(t, r.GitDir, "rev-parse", "refs/arun/native/"+testID) != receipt.Candidate {
		t.Fatal("invalid Native candidate or file meter")
	}
	check := func() error {
		return CheckNativeMeasurement(r.Exchange, &job, receipt.JobSHA256, receipt.MeasurementSHA256)
	}
	if err = check(); err != nil {
		t.Fatal(err)
	}
	replay, err := r.Receive(context.Background(), testID, nil)
	if err != nil || replay != receipt || calls != 1 {
		t.Fatal("Native replay did not recover original observation")
	}
	if err = os.WriteFile(filepath.Join(r.Exchange, "broker", testID, "observation.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if check() == nil {
		t.Fatal("changed worker observation was accepted")
	}
}
