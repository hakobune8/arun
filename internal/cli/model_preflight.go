package cli

import (
	"encoding/json"
	"errors"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/server"
	"github.com/spf13/cobra"
)

func init() {
	var directory, execution, receipt, billing string
	var gateway, inspect bool
	cmd := &cobra.Command{
		Use:   "model-preflight",
		Short: "Check a model connection under a protected goal budget",
		Long: `With --approved-gateway, send one fixed WP-01 request under a separately installed
stapis-k3s grant. A managed Final trial binds the approval to the installed
environment, candidate and ledger. The approved endpoint selects Chat Completions
or Responses. Responses must return a completed assistant message with text.
A protected upstream control record, mounted
credential, operator-approved prices and one shared persistent goal ledger are
required. The response records observed usage. Reconcile a separate protected
operator billing record using --billing-record even after a successful response.
See docs/arun-2.0-model-preflight.md for installation and reconciliation.

Without --approved-gateway, send the fixed message "Reply with OK." to an unbilled loopback fixture.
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
The loopback mode uses no cluster or production model credential.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (gateway && receipt != "") || (!gateway && billing != "") {
				return errors.New("--receipt is for the fixture and --billing-record requires --approved-gateway")
			}
			if inspect && (!gateway || billing != "") {
				return errors.New("--inspect requires --approved-gateway and cannot import billing")
			}
			var result rdad.PreflightResult
			var err error
			if inspect {
				result, err = rdad.InspectModelGatewayPreflight(cmd.Context(), directory, execution)
			} else if gateway {
				result, err = rdad.ModelGatewayPreflight(cmd.Context(), directory, execution, billing)
			} else {
				result, err = rdad.ModelPreflight(cmd.Context(), directory, execution, receipt)
			}
			if result.Status != "" {
				if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&directory, "directory", "", "Absolute path to the private persistent state directory for this goal")
	cmd.Flags().StringVar(&execution, "execution", "", "Stable execution ID for this probe")
	cmd.Flags().StringVar(&receipt, "receipt", "", "Private fixture receipt to reconcile a reserved execution")
	cmd.Flags().BoolVar(&inspect, "inspect", false, "Inspect the durable gateway goal balance and execution without sending")
	cmd.Flags().BoolVar(&gateway, "approved-gateway", false, "Use the separately approved WP-01 model gateway grant")
	cmd.Flags().StringVar(&billing, "billing-record", "", "Private independently sourced billing record filename in the gateway grant directory")
	rootCmd.AddCommand(cmd)

	var builderDir, builderExecution, builderBilling string
	var builderInspect, activatePlanAmendment bool
	builder := &cobra.Command{
		Use:   "model-proposal",
		Short: "Prepare a Native edit proposal under an approved model execution",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if activatePlanAmendment {
				if builderInspect || builderBilling != "" {
					return errors.New("plan amendment activation cannot inspect or import billing")
				}
				if err := rdad.ActivateFinalModelPlanAmendment(cmd.Context(), builderDir, builderExecution); err != nil {
					return err
				}
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"executionId": builderExecution, "status": "plan_amendment_active"})
			}
			result, err := rdad.ModelGatewayProposal(cmd.Context(), builderDir, builderExecution, builderBilling, builderInspect, server.AuthorizeModelProposal)
			if result.Status != "" {
				if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	builder.Flags().StringVar(&builderDir, "directory", "", "Absolute path to the existing private model goal ledger")
	builder.Flags().StringVar(&builderExecution, "execution", "", "Execution ID named by the Builder approval")
	builder.Flags().StringVar(&builderBilling, "billing-record", "", "Private independently sourced billing record filename")
	builder.Flags().BoolVar(&builderInspect, "inspect", false, "Check the approval and budget without a model call or proposal publication")
	builder.Flags().BoolVar(&activatePlanAmendment, "activate-plan-amendment", false, "Activate a protected Final amendment for an unused Builder slot without sending")
	rootCmd.AddCommand(builder)

	var rfcDirectory, rfcExecution, rfcBilling string
	rfc := &cobra.Command{
		Use:   "model-rfc-accounting",
		Short: "Inspect or reconcile an existing RFC model reservation",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			result, err := rdad.ModelGatewayRFCAccounting(cmd.Context(), rfcDirectory, rfcExecution, rfcBilling)
			if result.Status != "" {
				if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	rfc.Flags().StringVar(&rfcDirectory, "directory", "", "Absolute path to the private RFC model goal ledger")
	rfc.Flags().StringVar(&rfcExecution, "execution", "", "RFC execution ID from the protected ledger")
	rfc.Flags().StringVar(&rfcBilling, "billing-record", "", "Private independently sourced billing record filename")
	rootCmd.AddCommand(rfc)
}
