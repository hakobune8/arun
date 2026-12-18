// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Command arun-control performs one offline, operator-authorized ledger step.
// It is deliberately separate from the Web binary and controller image.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/hakobune8/arun/internal/server"
)

func main() { os.Exit(run()) }
func run() int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: arun-control stage|new-gitea|activate|checkpoint|restore-check /absolute/operator.json")
		return 2
	}
	result, err := server.RunControlOperation(ctx, os.Args[1], os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "control operation not confirmed; keep traffic isolated and reconcile")
		return 1
	}
	if json.NewEncoder(os.Stdout).Encode(result) != nil {
		return 1
	}
	return 0
}
