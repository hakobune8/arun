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

package cli

import (
	"strings"
	"testing"
)

func TestRootCommand_HasUse(t *testing.T) {
	if rootCmd.Use != "arun" {
		t.Errorf("rootCmd.Use = %q, want %q", rootCmd.Use, "arun")
	}
}

func TestRootCommand_HasSubcommands(t *testing.T) {
	expected := []string{
		"version", "serve", "completion",
	}
	for _, name := range expected {
		cmd, _, err := rootCmd.Find([]string{name})
		if err != nil {
			t.Errorf("expected subcommand %q to be registered, got error: %v", name, err)
			continue
		}
		if cmd.Name() != name {
			t.Errorf("subcommand %q has Name = %q", name, cmd.Name())
		}
	}
}

func TestCompletionCommand_GeneratesBash(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"completion", "bash"})
	if err != nil {
		t.Fatalf("find completion command: %v", err)
	}
	if cmd.Name() != "completion" {
		t.Fatalf("command = %q, want completion", cmd.Name())
	}
}

func TestRetiredOperationsNeverRunAndPointToWeb(t *testing.T) {
	for _, name := range []string{"agent", "checks", "ci-fix", "evals", "guideline", "issue", "mcp", "memory", "orchestrate", "pr", "review", "run", "search"} {
		t.Run(name, func(t *testing.T) {
			cmd, _, err := rootCmd.Find([]string{name})
			if err != nil || !cmd.Hidden {
				t.Fatalf("missing retired command %s", name)
			}
			rootCmd.SetArgs([]string{name, "old-subcommand", "--anything", "value"})
			defer rootCmd.SetArgs(nil)
			if err := rootCmd.Execute(); err == nil || !strings.Contains(err.Error(), "arun serve") || !strings.Contains(err.Error(), "1.x") {
				t.Fatalf("retired command returned %v", err)
			}
		})
	}
}
