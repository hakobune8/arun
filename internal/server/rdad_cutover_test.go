package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// These records would have been reconciled, scheduled and cleaned up at 1.x startup.
func seedLegacyHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("ARUN_HOME", home)
	past := time.Now().UTC().Add(-365 * 24 * time.Hour)
	stale := &orchestrationRecord{ID: "run-1111111111111111", Status: "running", CreatedAt: past, UpdatedAt: past}
	if err := saveOrchestrationRecord(stale); err != nil {
		t.Fatal(err)
	}
	due := &scheduleDefinition{
		ID: "schedule-2222222222222222", Status: scheduleStatusActive, Name: "due",
		Task: "report", Agents: []string{"reporter"}, Repo: ".", BaseBranch: "main",
		Schedule: scheduleSpec{Type: "interval", Interval: "1h", Timezone: "UTC"},
		Strategy: "sequential", NextRunAt: past, CreatedAt: past, UpdatedAt: past,
	}
	if err := saveSchedule(due); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(home, "runs", "run-3333333333333333")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "run.log"), []byte("previous run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(run, past, past); err != nil {
		t.Fatal(err)
	}
}

type legacyEntry struct {
	mode     fs.FileMode
	modified time.Time
	digest   [sha256.Size]byte
}

func snapshotLegacyHome(t *testing.T, root string) map[string]legacyEntry {
	t.Helper()
	entries := map[string]legacyEntry{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			t.Fatalf("unexpected symlink in legacy fixture: %s", path)
		}
		// On Windows, directory enumeration can return cached timestamps.
		// Read the metadata and contents from the entry's own handle.
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		value := legacyEntry{mode: st.Mode(), modified: st.ModTime().UTC()}
		if !st.IsDir() {
			data, err := io.ReadAll(f)
			if err != nil {
				return err
			}
			value.digest = sha256.Sum256(data)
		}
		entries[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestBetaServerCutover(t *testing.T) {
	legacy := t.TempDir()
	seedLegacyHome(t, legacy)
	before := snapshotLegacyHome(t, legacy)
	cfg, single := recoveryConfig(t)
	cfg.StartKey = ""
	saveRecoveryJSON(t, single, &cfg)
	base := filepath.Dir(single)
	registry := filepath.Join(base, "registry")
	if err := os.Mkdir(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	catalog := filepath.Join(base, "catalog.json")
	saveRecoveryJSON(t, catalog, &projectCatalog{
		Directory: registry, Registrars: []string{"owner"},
		Projects: []projectSpec{{projectName: projectName{ID: "beta", Name: "Beta"}, Config: single}},
	})
	for _, mode := range []struct{ name, grant, catalog string }{
		{"setup", "", ""}, {"phase", single, ""}, {"projects", "", catalog},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Setenv("ARUN_RDAD_CONFIG", mode.grant)
			t.Setenv("ARUN_RDAD_PROJECTS", mode.catalog)
			for i := 0; i < 2; i++ {
				checkBetaStartup(t, mode.name)
				after := snapshotLegacyHome(t, legacy)
				for path, want := range before {
					got, ok := after[path]
					if !ok {
						t.Errorf("startup %d removed %s", i+1, path)
					} else if got != want {
						t.Errorf("startup %d changed %s: mode %v -> %v, mtime %v -> %v, SHA256 %x -> %x",
							i+1, path, want.mode, got.mode, want.modified, got.modified, want.digest, got.digest)
					}
				}
				for path := range after {
					if _, ok := before[path]; !ok {
						t.Errorf("startup %d created %s", i+1, path)
					}
				}
			}
		})
	}
}

func checkBetaStartup(t *testing.T, mode string) {
	t.Helper()
	s := NewServer(0)
	listening := make(chan string, 1)
	s.server.BaseContext = func(l net.Listener) context.Context {
		listening <- l.Addr().String()
		return context.Background()
	}
	done := make(chan error, 1)
	go func() { done <- s.Start() }()
	var address string
	select {
	case address = <-listening:
	case err := <-done:
		t.Fatalf("server startup: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not listen")
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("server stopped: %v", err)
		}
	}()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + address + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	assertStatus(t, resp.StatusCode, http.StatusOK)
	assertStatus(t, serveRequest(s, "GET", "/api/auth/session", nil).Code, http.StatusOK)
	assertStatus(t, serveRequest(s, "GET", "/", nil).Code, http.StatusOK)

	want := http.StatusUnauthorized
	if mode == "setup" {
		want = http.StatusNotFound
	}
	assertStatus(t, serveRequest(s, "GET", "/api/rdad/projects", nil).Code, want)
	for _, path := range []string{
		"/api/runs", "/api/runs/run-1111111111111111", "/api/orchestrate",
		"/api/orchestrate/from-issue", "/api/orchestrate/templates", "/api/orchestrate/recommend",
		"/api/orchestrates", "/api/orchestrates/run-1111111111111111",
		"/api/orchestrates/run-1111111111111111/approval", "/api/orchestrates/run-1111111111111111/cancel",
		"/api/schedules", "/api/schedules/schedule-2222222222222222/run", "/api/notifications",
		"/api/storage", "/api/storage/cleanup", "/api/audit", "/api/agents", "/api/agents/repository",
		"/api/github/issues", "/api/search", "/api/settings/llm", "/api/repository-memory", "/api/repository-guidelines",
	} {
		for _, method := range []string{"GET", "POST", "OPTIONS"} {
			if w := serveRequest(s, method, path, nil); w.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404", method, path, w.Code)
			}
		}
	}
}
