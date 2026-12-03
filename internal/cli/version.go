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

	"github.com/spf13/cobra"
)

// Version is the current ARUN version, set at build time via ldflags.
var Version = "2.0.0-beta.2"

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the version number of ARUN",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Fprintf(cmd.OutOrStdout(), "ARUN %s\n", Version)
	},
}
