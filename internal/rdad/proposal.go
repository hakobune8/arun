package rdad

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// ProposalStore receives bounded edits from the Builder and keeps immutable
// copies inside the controller's private area before any dispatch.
type ProposalStore struct{ Inbox, Directory string }

var ErrProposalPending = errors.New("waiting for Builder proposal")

type Proposal struct {
	Goal        string               `json:"goal"`
	Phase       string               `json:"phase"`
	PlanVersion string               `json:"planVersion"`
	WP          string               `json:"wp"`
	Revision    int                  `json:"revision"`
	BaseSHA     string               `json:"baseSHA"`
	Edits       []native.Edit        `json:"edits"`
	Model       *proposalModelRecord `json:"model,omitempty"`
}

func validateRevision(base string, rev Revision) error {
	if rev.Meter != "" && rev.Meter != "files" {
		return errors.New("unknown usage meter")
	}
	if rev.Meter == "files" && int64(len(rev.Edits)) > rev.Units {
		return errors.New("edit count exceeds the file reservation")
	}
	if len(rev.ProposalPaths) == 0 {
		return native.ValidateInput(base, rev.Edits)
	}
	if !gitSHA.MatchString(base) || len(rev.Edits) != 0 || len(rev.ProposalPaths) > 64 {
		return errors.New("revision needs a fixed base and one edit source")
	}
	seen := map[string]bool{}
	for _, pattern := range rev.ProposalPaths {
		if pattern == "" || len(pattern) > 256 || path.Clean(pattern) != pattern || strings.HasPrefix(pattern, "/") ||
			strings.ContainsAny(pattern, "\\:\x00") || seen[pattern] {
			return errors.New("invalid proposal path rule")
		}
		// Only the file name may contain a wildcard. Granting access to a whole
		// repository, Git metadata, credentials, or arbitrary parent trees is unnecessary.
		for i, part := range strings.Split(pattern, "/") {
			if strings.HasPrefix(part, ".") || part == "" || (strings.ContainsAny(part, "*?[") && (i != strings.Count(pattern, "/") || part == "*" || strings.ContainsAny(part, "?["))) {
				return errors.New("invalid proposal path component")
			}
		}
		seen[pattern] = true
	}
	return nil
}

func (c *Controller) proposed(st *State, wp *Package, index int, base string) (string, error) {
	rev := wp.Attempts[index]
	if len(rev.ProposalPaths) == 0 {
		return "", nil
	}
	if c.Proposals == nil {
		return "", errors.New("builder inbox unavailable")
	}
	name := fmt.Sprintf("%s-r%d.json", wp.ID, index+1)
	data, err := readProposal(filepath.Join(c.Proposals.Inbox, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrProposalPending
	}
	if err != nil {
		return "", err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var p Proposal
	if err = d.Decode(&p); err != nil || d.Decode(&struct{}{}) != io.EOF {
		return "", errors.New("invalid Builder proposal")
	}
	if p.Goal != c.plan.Goal || p.Phase != c.plan.Phase || p.PlanVersion != c.plan.Version || p.WP != wp.ID || p.Revision != index+1 || p.BaseSHA != base {
		return "", errors.New("proposal belongs to a different work item or base")
	}
	if p.Model != nil {
		contract, err := verify.ContractDigest(currentContract(wp, st.Work[wp.ID]))
		if err != nil || !p.Model.matches(st.ProjectID, cmp.Or(st.ActivePlanSHA256, st.PlanSHA256), contract) {
			return "", errors.New("proposal model receipt does not match the current plan and verification contract")
		}
	}
	if err := validateProposalEdits(base, rev, p.Edits); err != nil {
		return "", err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	id := hex.EncodeToString(sum[:])
	dest := filepath.Join(c.Proposals.Directory, id+".json")
	if err := publishProposal(dest, raw); err != nil {
		return "", err
	}
	return id, nil
}

func validateProposalEdits(base string, rev Revision, edits []native.Edit) error {
	if err := native.ValidateInput(base, edits); err != nil {
		return err
	}
	if rev.Meter == "files" && int64(len(edits)) > rev.Units {
		return errors.New("proposal exceeds the reserved file budget")
	}
	for _, edit := range edits {
		allowed := false
		for _, pattern := range rev.ProposalPaths {
			ok, _ := path.Match(pattern, edit.Path)
			if ok {
				allowed = true
				break
			}
		}
		if !allowed {
			return errors.New("edit outside approved proposal paths")
		}
	}
	return nil
}

func publishProposal(dest string, raw []byte) error {
	if b, err := readProposal(dest); err == nil {
		if !bytes.Equal(b, raw) {
			return errors.New("proposal receipt mismatch")
		}
		return protectedfs.SyncParent(dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".proposal-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	ce := tmp.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	if err := protectedfs.Publish(tmp.Name(), dest); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		previous, readErr := readProposal(dest)
		if readErr != nil || !bytes.Equal(previous, raw) {
			return errors.New("proposal receipt mismatch")
		}
		return protectedfs.SyncParent(dest)
	}
	return nil
}

func (c *Controller) editsFor(wp *Package, a *Attempt) ([]native.Edit, error) {
	index := a.revisionIndex()
	if index < 0 || index >= len(wp.Attempts) {
		return nil, ErrInvalid
	}
	rev := wp.Attempts[index]
	if len(rev.ProposalPaths) == 0 {
		return rev.Edits, nil
	}
	if c.Proposals == nil || !sha256Text.MatchString(a.ProposalSHA256) {
		return nil, errors.New("proposal reference unavailable")
	}
	b, err := readProposal(filepath.Join(c.Proposals.Directory, a.ProposalSHA256+".json"))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	var p Proposal
	if hex.EncodeToString(sum[:]) != a.ProposalSHA256 || json.Unmarshal(b, &p) != nil || p.BaseSHA != a.BaseSHA || p.WP != wp.ID || p.Revision != index+1 {
		return nil, errors.New("sealed proposal changed")
	}
	return p.Edits, nil
}

func readProposal(path string) ([]byte, error) {
	f, err := openProposal(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const limit = 7 << 20
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, errors.New("proposal exceeds its file or size boundary")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit || int64(len(b)) != st.Size() {
		return nil, errors.New("proposal incomplete")
	}
	return b, nil
}
