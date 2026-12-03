package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestRegisteredProcessBindsIdentityAndAwaitsActualUsage(t *testing.T) {
	ctx := context.Background()
	r, j, _ := setupReceiver(t)
	j.Engine = "native"
	j.Capabilities = []string{"worker:" + r.Worker, "binary:" + r.CLISHA256}
	j.Meter = "files"
	raw, _ := json.Marshal(j)
	state := rdadtest.PrivateTempDir(t)
	executable := operatorFixture(t, state, "observer")
	program, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	answer := filepath.Join(state, "result")
	tool := LifecycleTool{Executable: executable, SHA256: digest(program), Args: []string{answer}}
	probe := func() (rdad.WorkerObservation, error) { return tool.Observe(ctx, r.Exchange, &j, raw, false) }
	if obs, err := probe(); err != nil || obs.Terminal {
		t.Fatal("pre-claim became a fault", obs, err)
	}
	dir := filepath.Join(r.Exchange, "broker", testID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publish(filepath.Join(dir, "job.sha256"), []byte(digest(raw))); err != nil {
		t.Fatal(err)
	}
	if obs, err := probe(); err != nil || obs.Terminal {
		t.Fatal("claim before binding became a fault", obs, err)
	}
	if err := recordJSON(filepath.Join(dir, "worker-identity.json"), receiverIdentity{Worker: r.Worker, ExecutableSHA256: r.CLISHA256}); err != nil {
		t.Fatal(err)
	}
	observed := lifecycleResponse{Worker: r.Worker, ExecutionID: testID, Generation: 1, JobSHA256: digest(raw), State: "lost",
		Binding: processBinding{"real-pod", 42, "289", r.CLISHA256}, ObservedAt: time.Now(), EvidenceSHA256: digest([]byte("inspection"))}
	respond := func() {
		b, _ := json.Marshal(observed)
		if err := os.WriteFile(answer, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	respond()
	if _, err := probe(); err == nil {
		t.Fatal("accepted terminal before seeing process live")
	}
	observed.State = "live"
	respond()
	if obs, err := probe(); err != nil || obs.Terminal {
		t.Fatal(obs, err)
	}
	// The original process can exit while the receiver is reading its stdout.
	// Its pending delivery still owns the output until the transport returns.
	transport, err := rdad.TryWorkerDelivery(dir)
	if err != nil {
		t.Fatal(err)
	}
	observed.State = "terminated"
	respond()
	if obs, err := probe(); err != nil || obs.Terminal {
		t.Fatal("normal response fenced in flight", obs, err)
	}
	if err := transport.Close(); err != nil {
		t.Fatal(err)
	}
	observed.State = "lost"
	observed.Binding.PID++
	respond()
	if _, err := probe(); err == nil {
		t.Fatal("cross-process loss")
	}
	observed.Binding.PID--
	observed.ObservedAt = time.Now()
	respond()
	if obs, err := probe(); err != nil || !obs.Terminal || obs.Units != nil {
		t.Fatal("unmeasured loss released reservation", obs, err)
	}
	zero := int64(0)
	observed.Units = &zero
	respond()
	if obs, err := probe(); err != nil || obs.Units == nil || *obs.Units != 0 {
		t.Fatal(obs, err)
	}
	if err := os.Remove(executable); err != nil {
		t.Fatal(err)
	}
	if obs, err := probe(); err != nil || !obs.Terminal || obs.Units == nil {
		t.Fatal("replay lost durable measured outcome", obs, err)
	}
}

func TestLostWorkerRefusesLateSuccessfulNativeOutput(t *testing.T) {
	ctx := context.Background()
	r, j, _ := setupReceiver(t)
	r.Engine = "native"
	j.Engine = "native"
	j.Meter = "files"
	j.Capabilities = []string{"worker:" + r.Worker, "binary:" + r.CLISHA256}
	raw, _ := json.Marshal(j)
	if err := os.WriteFile(filepath.Join(r.Exchange, "jobs", testID+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r.Fence = func(_ context.Context, _ rdad.Dispatch, fn func() error) error { return fn() }
	_, err := r.Receive(ctx, testID, func(context.Context, []byte) ([]byte, error) {
		if err := recordJSON(filepath.Join(r.Exchange, "broker", testID, "process-end.json"), map[string]string{"state": "lost"}); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(Output{Native: &NativeIdentity{Worker: r.Worker, OS: "linux", BinarySHA256: r.CLISHA256}, JobSHA256: digest(raw), ExecutionID: testID, Edits: j.Request.Edits})
	})
	if err == nil {
		t.Fatal("staged late successful output")
	}
	if _, err = os.Stat(filepath.Join(r.Exchange, "results", testID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected worker receipt")
	}
}
