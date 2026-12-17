// Package rdad controls opt-in, single-repository development under a fixed plan.
package rdad

import (
	"time"

	"github.com/hakobune8/arun/internal/rdad/admission"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// Plan is installed by the owner, outside the candidate repository. Operations on
// the HTTP interface can only name work and revisions covered by this grant.
type Plan struct {
	ModelScope *admission.Identity `json:"modelScope,omitempty"`
	Goal       string              `json:"goal"`
	Phase      string              `json:"phase"`
	Version    string              `json:"version"`
	Owner      string              `json:"owner"`
	Expires    time.Time           `json:"expires"`
	Revoked    bool                `json:"revoked,omitempty"`
	Operations []string            `json:"operations"`
	Budget     int64               `json:"budget"`
	Delegates  []Delegation        `json:"delegates,omitempty"`
	Packages   []Package           `json:"packages"`
}

type Package struct {
	ModelPreset      *admission.Preset `json:"modelPreset,omitempty"`
	Publication      *PublicationGrant `json:"publication,omitempty"`
	ID               string            `json:"id"`
	BaseSHA          string            `json:"baseSHA"`
	HumanGate        *bool             `json:"humanGate,omitempty"`
	DependsOn        []string          `json:"dependsOn,omitempty"`
	Capabilities     []string          `json:"capabilities,omitempty"`
	RecheckContracts []verify.Contract `json:"recheckContracts,omitempty"`
	Contract         verify.Contract   `json:"contract"`
	Attempts         []Revision        `json:"attempts"`
}

type Revision struct {
	Meter         string        `json:"meter,omitempty"`
	ProposalPaths []string      `json:"proposalPaths,omitempty"`
	Edits         []native.Edit `json:"edits"`
	Units         int64         `json:"units"`
}

type Attempt struct {
	PlanSHA256     string          `json:"planSHA256,omitempty"`
	Dispatched     bool            `json:"dispatched,omitempty"`
	WorkerEnd      string          `json:"workerEnd,omitempty"`
	BrowserLease   *BrowserLease   `json:"browserLease,omitempty"`
	ReportedSHA    string          `json:"reportedSHA,omitempty"` // a returned build result awaiting independent handle reconciliation
	Revision       int             `json:"revision,omitempty"`    // one-based approved revision, independent of lease generation
	Terminated     bool            `json:"terminated,omitempty"`
	ProposalSHA256 string          `json:"proposalSHA256,omitempty"`
	ID             string          `json:"id"`
	Number         int             `json:"number"`
	Generation     int             `json:"generation"`
	State          string          `json:"state"`
	Operation      string          `json:"operation,omitempty"`
	Rechecks       []verify.Result `json:"rechecks,omitempty"`
	BaseSHA        string          `json:"baseSHA"`
	CandidateSHA   string          `json:"candidateSHA,omitempty"`
	Reserved       int64           `json:"reserved"`
	Spent          *int64          `json:"spent,omitempty"`
	Verification   *verify.Result  `json:"verification,omitempty"`
}

// RecoveryAssignment is projected from the same grant that authorizes the
// phase owner to restore execution. It is never supplied by a builder.
type RecoveryAssignment struct {
	Owner    string `json:"owner"`
	TargetOS string `json:"targetOS"`
}

type Work struct {
	PlanRevision *PlanRevision `json:"planRevision,omitempty"`
	// StopID and recovery actions are derived for the current viewer.
	StopID                string                  `json:"stopId,omitempty"`
	CanRequestRecovery    bool                    `json:"canRequestRecovery,omitempty"`
	RecoverySetupRequired bool                    `json:"recoverySetupRequired,omitempty"`
	RecoveryHistory       []RecoveryRequest       `json:"recoveryHistory,omitempty"`
	RecoveryRequest       *RecoveryRequest        `json:"recoveryRequest,omitempty"`
	Recovery              *RecoveryAssignment     `json:"recovery,omitempty"`
	IterationOffset       int                     `json:"iterationOffset,omitempty"`
	BlockedKind           string                  `json:"blockedKind,omitempty"`
	Publications          map[string]*Publication `json:"publications,omitempty"`
	// ContractIndex survives candidate changes. Zero denotes the original contract.
	ContractIndex *int      `json:"contractIndex,omitempty"`
	ID            string    `json:"id"`
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	Attempts      []Attempt `json:"attempts"`
	RequestID     string    `json:"requestId,omitempty"`
	NextOperation string    `json:"nextOperation,omitempty"`
}

type Event struct {
	CandidateSHA   string    `json:"candidateSHA,omitempty"`
	ManifestSHA256 string    `json:"manifestSHA256,omitempty"`
	Sequence       int       `json:"sequence"`
	At             time.Time `json:"at"`
	WP             string    `json:"wp,omitempty"`
	Actor          string    `json:"actor"`
	Action         string    `json:"action"`
	Reason         string    `json:"reason,omitempty"`
	RequestID      string    `json:"requestId,omitempty"`
	TargetSHA256   string    `json:"targetSHA256,omitempty"`
	Decision       string    `json:"decision,omitempty"`
	Outcome        string    `json:"outcome,omitempty"`
}

type Operation struct {
	SpecSHA256 string `json:"specSHA256"`
	Handle     string `json:"handle"`
}

type State struct {
	sharedRevision      int64
	ActivePlanSHA256    string                  `json:"activePlanSHA256,omitempty"`
	ProjectID           string                  `json:"projectId,omitempty"`
	BrowserLeaseVersion int                     `json:"browserLeaseVersion,omitempty"`
	Ledger              BudgetLedger            `json:"ledger"`
	needsWrite          bool                    // an older record was upgraded in memory
	Schema              int                     `json:"schema"`
	PlanSHA256          string                  `json:"planSHA256"`
	Goal                string                  `json:"goal"`
	Phase               string                  `json:"phase"`
	PlanVersion         string                  `json:"planVersion"`
	Work                map[string]*Work        `json:"work"`
	Operations          map[string]Operation    `json:"operations"`
	Events              []Event                 `json:"events"`
	Requests            map[string]*GateRequest `json:"requests,omitempty"`
	GatePlan            []GateForecast          `json:"gatePlan,omitempty"`
}
