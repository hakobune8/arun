// Package native runs bounded edits through ARUN's agent runtime in a disposable workspace.
package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/hakobune8/arun/internal/agent"
	"github.com/hakobune8/arun/internal/factory"
	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/runtime"
	"github.com/hakobune8/arun/internal/sandbox"
	"github.com/hakobune8/arun/internal/task"
)

const WorkerArg = "__rdad_native_worker"
const maxContent = 1 << 20

type Edit struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

// A deletion has no content field, including an explicitly empty one.
func (e *Edit) UnmarshalJSON(raw []byte) error {
	var v struct {
		Path    string          `json:"path"`
		Content json.RawMessage `json:"content"`
		Delete  bool            `json:"delete"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return err
	}
	edit := Edit{Path: v.Path, Delete: v.Delete}
	if v.Content != nil {
		if v.Delete {
			return errors.New("delete and content cannot be combined")
		}
		if err := json.Unmarshal(v.Content, &edit.Content); err != nil {
			return err
		}
	}
	*e = edit
	return nil
}

type Request struct {
	BaseSHA     string `json:"base_sha"`
	ExecutionID string `json:"execution_id"`
	Attempt     int    `json:"attempt"`
	Edits       []Edit `json:"edits"`
}

var fullSHA = regexp.MustCompile("^[0-9a-f]{40}$")
var component = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$")

// ValidateInput checks the same repository format and edit limits used by the
// native worker. Controllers can reject an invalid revision before reserving it.
func ValidateInput(base string, edits []Edit) error {
	if !fullSHA.MatchString(base) {
		return errors.New("native worker requires a full lowercase SHA-1 commit ID")
	}
	return validateEdits(edits)
}

func validateEdits(edits []Edit) error {
	if len(edits) == 0 || len(edits) > 64 {
		return errors.New("require 1 to 64 approved edits")
	}
	seen := make(map[string]bool)
	total := 0
	for _, edit := range edits {
		path := strings.ToLower(edit.Path)
		if len(path) > 256 || seen[path] || (!edit.Delete && edit.Content == "") || (edit.Delete && edit.Content != "") || !utf8.ValidString(edit.Content) {
			return errors.New("duplicate or invalid edit")
		}
		for _, part := range strings.Split(path, "/") {
			if !component.MatchString(part) || strings.HasSuffix(part, ".") {
				return errors.New("edit path contains a disallowed component")
			}
		}
		seen[path] = true
		total += len(edit.Content)
		if total > maxContent {
			return errors.New("edit content exceeds 1 MiB")
		}
	}
	for name := range seen {
		for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
			if seen[dir] {
				return errors.New("a file and its child cannot both be edited")
			}
		}
	}
	return nil
}

// MainWorker is the fixed entry point invoked by the broker through sandbox-exec.
// It receives only approved edits, without controller state, Git metadata or evidence.
func MainWorker() error {
	canary := os.Getenv("ARUN_RDAD_BOUNDARY")
	if canary == "" {
		return errors.New("missing worker boundary")
	}
	if err := workerBoundary(canary); err != nil {
		return err
	}
	if err := confirmWorker(); err != nil {
		return err
	}
	// JSON escaping may expand a single input byte into six characters.
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 7*maxContent+1))
	if err != nil || len(data) > 7*maxContent {
		return errors.New("invalid worker input size")
	}
	var edits []Edit
	if err := json.Unmarshal(data, &edits); err != nil {
		return err
	}
	if string(data) == "null" {
		return nil
	} // fixed capability probe
	if err := validateEdits(edits); err != nil {
		return err
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	return runApprovedEdits(root, edits)
}

func runApprovedEdits(root string, edits []Edit) error {
	steps := make([]runtime.Step, len(edits))
	for i, edit := range edits {
		steps[i] = runtime.Step{StepNumber: i + 1, Action: "edit", Description: "Apply the approved edit", TargetFiles: []string{edit.Path}}
	}
	response := func(value interface{}) llm.ChatResponse {
		data, _ := json.Marshal(value)
		return llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: string(data)}}}}
	}
	replies := []llm.ChatResponse{response(runtime.Plan{Summary: "Apply approved edits", Steps: steps})}
	for _, edit := range edits {
		replies = append(replies, response(map[string]string{"action": "edit", "file": edit.Path, "content": edit.Content}))
	}
	replies = append(replies, response(runtime.ReviewResult{Summary: "Submit for independent verification"}))
	client := llm.NewMockLLMClient(replies)
	inst, err := factory.NewFactory(root).CreateAgentWithClient(&factory.AgentDef{Name: "go-backend", Tools: []string{"write_file"}}, client)
	if err != nil {
		return err
	}
	builder, err := agent.DefaultRegistry().Create(inst.Def.Name, inst.LLM)
	if err != nil {
		return err
	}
	ws := sandbox.NewLocalSandbox(root)
	if err := ws.PrepareRun("native"); err != nil {
		return err
	}
	rt := runtime.NewRuntime(client, inst.Profile, ws, &runtime.Config{}, builder)
	rt.Registry = inst.Registry
	rt.Hooks.AfterExecute = func(_ context.Context, _ *runtime.RunContext, result *runtime.ExecutionResult) error {
		if result == nil || len(result.StepResults) != len(edits) {
			return errors.New("incomplete native execution")
		}
		for _, step := range result.StepResults {
			if !step.Success {
				return fmt.Errorf("edit step %d failed: %s", step.StepNumber, step.Error)
			}
		}
		return nil
	}
	return rt.Run(context.Background(), &task.Task{ID: "native", Title: "Apply approved candidate edits", Repo: root})
}
