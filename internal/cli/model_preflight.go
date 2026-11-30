package cli

import (
	"encoding/json"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/spf13/cobra"
)

func init() {
	var directory, execution, receipt string
	cmd := &cobra.Command{
		Use:   "model-preflight",
		Short: "Exercise a metered model request against an operator's local test fixture",
		Long: `Send the fixed message "Reply with OK." to an unbilled loopback fixture.
The operator installs model-preflight-policy.json in the private state directory.
Every execution shares this directory's pinned policy, call, token and time budgets.
Retry with the same execution ID to read its result. A lost response holds the
reservation until the operator supplies a matching private fixture receipt.
An over-budget receipt records actual usage and blocks new calls across restarts.
The result identifies the execution that exceeded its reservation or goal budget.
A response with complete usage but no usable completion records its charge and
reports a failed probe, including when the same execution is read again.
The private directory holds one policy for the entire local test goal. For example:

  {"environment":"local-fixture","goal":"wp01","model":"fixture",
   "endpoint":"http://127.0.0.1:8000/v1/chat/completions","expires":"<RFC3339>",
   "maxCalls":4,"maxTokens":64,"maxSeconds":60,
   "inputTokenCap":8,"outputTokenCap":8,"timeoutSeconds":5}

The operator confirms the fixed prompt fits inputTokenCap for this fixture.
The fixture returns the model, a completion choice, its unique ID and token usage.
For a lost response, reconcile its independently recorded local observation with
executionId, policySHA256 (sent as headers), receiptId, explicit inputTokens and
outputTokens, and elapsedMillis. Keep the directory and files private.
This entry point uses no cluster or production model credential.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			result, err := rdad.ModelPreflight(cmd.Context(), directory, execution, receipt)
			if result.Status != "" {
				if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&directory, "directory", "", "Absolute path to an existing private fixture directory")
	cmd.Flags().StringVar(&execution, "execution", "", "Stable execution ID for this probe")
	cmd.Flags().StringVar(&receipt, "receipt", "", "Private fixture receipt to reconcile a reserved execution")
	rootCmd.AddCommand(cmd)
}
