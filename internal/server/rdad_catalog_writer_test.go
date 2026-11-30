// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

// The first server is a separate process so killing it exercises the OS lease.
func TestRDADCatalogWriterProcess(t *testing.T) {
	if ready := os.Getenv("ARUN_TEST_CATALOG_WRITER_READY"); ready != "" {
		s := NewServer(0)
		s.server.BaseContext = func(net.Listener) context.Context {
			if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		}
		t.Fatal(s.Start())
	}
	root, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	catalog := projectCatalog{Directory: filepath.Join(root, "registry")}
	if err := os.Mkdir(catalog.Directory, 0o700); err != nil {
		t.Fatal(err)
	}
	catalogPath := filepath.Join(root, "catalog.json")
	saveRecoveryJSON(t, catalogPath, catalog)
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_RDAD_PROJECTS", catalogPath)
	t.Setenv("ARUN_RDAD_LISTEN_HOST", "")
	t.Setenv("ARUN_TLS_CERT_FILE", "")
	t.Setenv("ARUN_TLS_KEY_FILE", "")

	ready := filepath.Join(root, "ready")
	// #nosec G204 -- the child runs only this test in the same test executable.
	cmd := exec.Command(os.Args[0], "-test.run=^TestRDADCatalogWriterProcess$")
	cmd.Env = append(os.Environ(), "ARUN_TEST_CATALOG_WRITER_READY="+ready)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill := sync.OnceFunc(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	t.Cleanup(kill)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first catalog server did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The serving process has an empty catalog. A contender that ran
	// recovery before acquiring the registry would create this new store.
	cfg, grantPath := recoveryConfig(t)
	cfg.StartKey = ""
	saveRecoveryJSON(t, grantPath, cfg)
	spec := projectSpec{projectName: projectName{ID: "pending", Name: "Pending"}, Config: grantPath}
	catalog.Projects = []projectSpec{spec}
	saveRecoveryJSON(t, filepath.Join(catalog.Directory, "pending.json"), bindingFor(&spec, &cfg))
	saveRecoveryJSON(t, catalogPath, catalog)
	requireBusy := func() {
		t.Helper()
		contender := NewServer(0)
		// If a regression reaches listen, stop the unexpected server and fail.
		contender.server.BaseContext = func(net.Listener) context.Context {
			go func() { _ = contender.Shutdown(context.Background()) }()
			return context.Background()
		}
		if err := contender.Start(); !errors.Is(err, rdad.ErrBusy) {
			t.Fatalf("second catalog writer: %v", err)
		}
	}
	requireBusy()
	controller := filepath.Join(cfg.Directory, "controller")
	if _, err := os.Stat(controller); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second process reached recovery before acquiring the lease: %v", err)
	}
	kill()

	// Restart on the same registry. Keep a request in flight while shutting
	// down and verify the next writer cannot start until the request retires.
	s := NewServer(0)
	listening := make(chan string, 1)
	s.server.BaseContext = func(l net.Listener) context.Context {
		listening <- l.Addr().String()
		return context.Background()
	}
	entered, release := make(chan struct{}), make(chan struct{})
	allow := sync.OnceFunc(func() { close(release) })
	t.Cleanup(allow)
	handler := s.server.Handler
	s.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		handler.ServeHTTP(w, r)
	})
	stopped := make(chan error, 1)
	go func() { stopped <- s.Start() }()
	t.Cleanup(func() { allow(); _ = s.Shutdown(context.Background()) })
	var addr string
	select {
	case addr = <-listening:
	case err := <-stopped:
		t.Fatalf("restart after process death: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("restart did not listen")
	}
	if _, err := os.Stat(controller); err != nil {
		t.Fatalf("new writer did not recover the registered project: %v", err)
	}
	requestDone := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/api/health") // #nosec G107 -- local test server's address.
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				err = fmt.Errorf("health status %d", resp.StatusCode)
			}
		}
		requestDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("request did not enter the server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	err = s.Shutdown(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("in-flight request should still be draining: %v", err)
	}
	requireBusy()
	allow()
	if err := <-requestDone; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-stopped:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("catalog server did not drain")
	}
	lease, err := rdad.TryCatalogWriter(catalog.Directory)
	if err != nil {
		t.Fatalf("writer lease after graceful restart: %v", err)
	}
	lease.Close()
	if runtime.GOOS != "windows" {
		// A symlink to container-local storage would give each Pod a
		// different inode even though they share the catalog directory.
		lockPath := filepath.Join(catalog.Directory, "catalog.lock")
		if err := os.Remove(lockPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "outside-lock"), lockPath); err != nil {
			t.Fatal(err)
		}
		if _, err := rdad.TryCatalogWriter(catalog.Directory); !errors.Is(err, rdad.ErrInvalid) {
			t.Fatalf("accepted redirected catalog lock: %v", err)
		}
	}
}
