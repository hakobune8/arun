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
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "arun",
	Short: "ARUN 2.0 Beta — Linux/Web project server",
	Long: `ARUN 2.0 Beta runs approved work in registered Git repositories.
Start the server with ARUN_RDAD_PROJECTS=/absolute/path/catalog.json arun serve.
Sign in to the Web UI to register a project, start its Phase, and review results.

Web のプロジェクト一覧で登録し、登録したプロジェクトの詳細画面から Phase を開始します。
導入手順は配布物の docs/arun-2.0-install.md を参照してください。`,
	SilenceUsage:  true,
	SilenceErrors: true,
}

// Execute runs the root command and returns a failing exit status for retired 1.x operations.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const retiredGuidance = "2.0 では arun serve で起動し、Web のプロジェクト一覧で登録し、詳細画面から Phase を開始します。終了する機能は docs/arun-1.x-end-of-support.md を参照してください。"

func init() {
	rootCmd.AddCommand(versionCmd)
	// Match legacy flags and nested subcommands too, without opening any 1.x state.
	for _, name := range []string{"agent", "checks", "ci-fix", "evals", "guideline", "issue", "mcp", "memory", "orchestrate", "pr", "review", "run", "search"} {
		rootCmd.AddCommand(&cobra.Command{
			Use: name, Short: "1.x の操作（2.0 では終了）", Long: retiredGuidance, Hidden: true, DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return fmt.Errorf("arun %s は 1.x の操作です。%s", cmd.Name(), retiredGuidance)
			},
		})
	}
}
