package cli

import (
	"encoding/json"
	"io"

	"github.com/hakobune8/arun/internal/github"
	"github.com/spf13/cobra"
)

func init() {
	var repository string
	var repoID, issue int64
	var jwtStdin bool
	cmd := &cobra.Command{
		Use:   "issue-preflight",
		Short: "Read one designated GitHub.com issue with a repository-scoped App token",
		Long: `Read a designated existing issue and print its identifiers and snapshot SHA-256.
Supply GITHUB_APP_ID, GITHUB_APP_INSTALLATION_ID and GITHUB_APP_PRIVATE_KEY
or GITHUB_APP_PRIVATE_KEY_FILE through the operator environment. With
--app-jwt-stdin, supply a short-lived RS256 App JWT on standard input instead
of installing the signing key. The token is never included in the evidence.
The repository ID and owner/name must both match. The probe requests issues:read
on that repository. It does not print the title, body, or credentials.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var jwtInput io.Reader
			if jwtStdin {
				jwtInput = cmd.InOrStdin()
			}
			evidence, err := github.PreflightIssue(cmd.Context(), repository, repoID, issue, jwtInput)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(evidence)
		},
	}
	cmd.Flags().StringVar(&repository, "repository", "", "Expected GitHub repository in owner/name form")
	cmd.Flags().Int64Var(&repoID, "repository-id", 0, "Expected immutable GitHub repository ID")
	cmd.Flags().Int64Var(&issue, "issue", 0, "Number of the existing issue to read")
	cmd.Flags().BoolVar(&jwtStdin, "app-jwt-stdin", false, "Read a short-lived GitHub App JWT from standard input")
	rootCmd.AddCommand(cmd)
}
