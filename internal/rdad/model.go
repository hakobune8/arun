// Package rdad controls opt-in, single-repository development under a fixed plan.
package rdad

import (
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// Plan is installed by the owner, outside the candidate repository. Operations on
// the HTTP interface can only name work and revisions covered by this grant.
type Plan struct {
	Goal       string    `json:"goal"`
	Phase      string    `json:"phase"`
	Version    string    `json:"version"`
	Owner      string    `json:"owner"`
	Expires    time.Time `json:"expires"`
	Revoked    bool      `json:"revoked,omitempty"`
	Operations []string  `json:"operations"`
	Budget     int64     `json:"budget"`
	Packages   []Package `json:"packages"`
}

type Package struct {
	ID           string          `json:"id"`
	BaseSHA      string          `json:"baseSHA"`
	DependsOn    []string        `json:"dependsOn,omitempty"`
	Capabilities []string        `json:"capabilities,omitempty"`
	Contract     verify.Contract `json:"contract"`
	Attempts     []Revision      `json:"attempts"`
}

type Revision struct {
	Edits []native.Edit `json:"edits"`
	Units int64         `json:"units"`
}

type Attempt struct {
	ID           string         `json:"id"`
	Number       int            `json:"number"`
	Generation   int            `json:"generation"`
	State        string         `json:"state"`
	BaseSHA      string         `json:"baseSHA"`
	CandidateSHA string         `json:"candidateSHA,omitempty"`
	Reserved     int64          `json:"reserved"`
	Spent        *int64         `json:"spent,omitempty"`
	Verification *verify.Result `json:"verification,omitempty"`
}

type Work struct {
	ID       string    `json:"id"`
	State    string    `json:"state"`
	Reason   string    `json:"reason,omitempty"`
	Attempts []Attempt `json:"attempts"`
}

type Event struct {
	Sequence int       `json:"sequence"`
	At       time.Time `json:"at"`
	WP       string    `json:"wp,omitempty"`
	Actor    string    `json:"actor"`
	Action   string    `json:"action"`
	Reason   string    `json:"reason,omitempty"`
}

type Operation struct {
	SpecSHA256 string `json:"specSHA256"`
	Handle     string `json:"handle"`
}

type State struct {
	Schema      int                  `json:"schema"`
	PlanSHA256  string               `json:"planSHA256"`
	Goal        string               `json:"goal"`
	Phase       string               `json:"phase"`
	PlanVersion string               `json:"planVersion"`
	Work        map[string]*Work     `json:"work"`
	Operations  map[string]Operation `json:"operations"`
	Events      []Event              `json:"events"`
}
