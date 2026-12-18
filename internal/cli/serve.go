// Copyright 2026 ARUN Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package cli implements the command-line interface commands for ARUN.
package cli

import (
	"context"
	"errors"
	"net/http"
	"os/signal"
	"syscall"

	"github.com/hakobune8/arun/internal/server"
	"github.com/spf13/cobra"
)

var servePort int
var sharedControl bool

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the project Web UI",
	Args:  cobra.NoArgs,
	RunE:  func(cmd *cobra.Command, _ []string) error { return runServe(cmd.Context()) },
}

func init() {
	rootCmd.AddCommand(serveCmd)
	serveCmd.Flags().BoolVar(&sharedControl, "shared-control", false, "require the activated 2.1 PostgreSQL ledger and peer mTLS")
	serveCmd.Flags().IntVarP(&servePort, "port", "p", 8080, "HTTP server port")
}

func runServe(parent context.Context) error {
	ctx, stop := signal.NotifyContext(parent, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := server.NewServer(servePort)
	serving := make(chan error, 1)
	start := srv.Start
	if sharedControl {
		start = srv.StartShared
	}
	go func() { serving <- start() }()
	select {
	case err := <-serving:
		return err
	case <-ctx.Done():
		stop()
		if err := srv.Shutdown(context.Background()); err != nil {
			return err
		}
		err := <-serving
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
