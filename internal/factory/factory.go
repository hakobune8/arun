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

package factory

import (
	"context"
	"fmt"
	"os"

	"github.com/hakobune8/arun/internal/agent"
	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/profile"
	"github.com/hakobune8/arun/internal/runtime"
	"github.com/hakobune8/arun/internal/safety"
	"github.com/hakobune8/arun/internal/tools"
)

// Factory creates and manages agent instances from configuration templates.
type Factory struct {
	profiles  map[string]*profile.Profile
	llmConfig llm.Config
	workDir   string
}

// NewFactory creates a new Factory with the given working directory.
func NewFactory(workDir string) *Factory {
	return &Factory{
		profiles:  make(map[string]*profile.Profile),
		llmConfig: llm.DefaultConfig(),
		workDir:   workDir,
	}
}

// RegisterProfile registers a named profile for agent creation.
func (f *Factory) RegisterProfile(name string, prof *profile.Profile) {
	f.profiles[name] = prof
}

// LoadProfile loads a profile from a file path.
func (f *Factory) LoadProfile(path string) (*profile.Profile, error) {
	return profile.Load(path)
}

// CreateAgent creates a fully initialized agent instance from an agent definition.
func (f *Factory) CreateAgent(def *AgentDef) (*AgentInstance, error) {
	return f.CreateAgentWithClient(def, llm.NewLiteLLMClient(f.llmConfig))
}

// CreateAgentWithClient builds the usual tool registry and profile for a supplied backend.
func (f *Factory) CreateAgentWithClient(def *AgentDef, llmClient llm.LLMClient) (*AgentInstance, error) {
	if llmClient == nil {
		return nil, fmt.Errorf("LLM client is required")
	}
	var prof *profile.Profile
	var ok bool
	if def.Profile != "" {
		prof, ok = f.profiles[def.Profile]
	}
	if !ok || def.Profile == "" {
		p := profile.DefaultProfile()
		prof = &p
	}
	prof.Name = def.Name
	if def.Role != "" {
		prof.Role = def.Role
	}

	if def.Model != "" {
		prof.LLM.Model = def.Model
	}
	if len(def.Tools) > 0 {
		prof.Tools.Allow = def.Tools
	}
	if def.Limits.MaxIterations > 0 {
		prof.Limits.MaxIterations = def.Limits.MaxIterations
	}
	if def.Limits.MaxRetries > 0 {
		prof.Limits.MaxRetries = def.Limits.MaxRetries
	}

	registry := tools.NewRegistry()
	policy := safety.NewCommandPolicy(prof.Tools.DenyCommands)

	allowed := make(map[string]bool)
	for _, t := range prof.Tools.Allow {
		allowed[t] = true
	}

	if allowed["read_file"] || len(prof.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewReadFileTool(f.workDir))
	}
	if allowed["write_file"] || len(prof.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewWriteFileTool(f.workDir))
	}
	if allowed["search"] || len(prof.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewSearchTool(f.workDir))
	}
	if allowed["shell"] || len(prof.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewShellTool(policy, f.workDir))
	}
	if allowed["git"] || len(prof.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewGitTool(f.workDir))
	}
	if allowed["test"] || len(prof.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewTestTool(f.workDir))
	}

	return &AgentInstance{
		Def:      def,
		Profile:  prof,
		LLM:      llmClient,
		Registry: registry,
	}, nil
}

// CreateAgentsFromTemplate creates agent instances from a template.
func (f *Factory) CreateAgentsFromTemplate(tmpl *AgentTemplate) ([]*AgentInstance, error) {
	var agents []*AgentInstance
	for _, def := range tmpl.Agents {
		agent, err := f.CreateAgent(&def)
		if err != nil {
			return nil, fmt.Errorf("create agent %s: %w", def.Name, err)
		}
		agents = append(agents, agent)
	}
	return agents, nil
}

// CreateAgentsFromFile loads a template from a file and creates agent instances.
func (f *Factory) CreateAgentsFromFile(path string) ([]*AgentInstance, error) {
	tmpl, err := LoadTemplate(path)
	if err != nil {
		return nil, err
	}
	return f.CreateAgentsFromTemplate(tmpl)
}

// DefaultLLMConfig returns the default LLM configuration used by the factory.
func (f *Factory) DefaultLLMConfig() llm.Config {
	return f.llmConfig
}

// WorkDir returns the working directory for tool execution.
func (f *Factory) WorkDir() string {
	return f.workDir
}

// ListAgents returns the names of all registered profiles.
func (f *Factory) ListAgents() ([]string, error) {
	var names []string
	for k := range f.profiles {
		names = append(names, k)
	}
	return names, nil
}

// CreateFromDefinition creates a fully initialized runtime.Agent from a
// versioned agent Definition. No manual wiring of LLM, tools, or sandbox
// is required by the caller. It returns the agent and the LLM client.
func (f *Factory) CreateFromDefinition(def *agent.Definition) (runtime.Agent, llm.LLMClient, error) {
	if def == nil {
		return nil, nil, fmt.Errorf("definition is nil")
	}

	llmCfg := llm.DefaultConfig()
	if def.Spec.LLM.Model != "" {
		llmCfg.ModelCoder = def.Spec.LLM.Model
	}
	llmClient := llm.NewLiteLLMClient(llmCfg)

	registry := tools.NewRegistry()
	policy := safety.NewCommandPolicy(def.Spec.Safety.DenyCommands)

	allowed := make(map[string]bool)
	for _, t := range def.Spec.Tools.Allow {
		allowed[t] = true
	}

	if allowed["read_file"] || len(def.Spec.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewReadFileTool(f.workDir))
	}
	if allowed["write_file"] || len(def.Spec.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewWriteFileTool(f.workDir))
	}
	if allowed["search"] || len(def.Spec.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewSearchTool(f.workDir))
	}
	if allowed["shell"] || len(def.Spec.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewShellTool(policy, f.workDir))
	}
	if allowed["git"] || len(def.Spec.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewGitTool(f.workDir))
	}
	if allowed["test"] || len(def.Spec.Tools.Allow) == 0 {
		registry.MustRegister(tools.NewTestTool(f.workDir))
	}

	agt := agent.NewBaseAgent(def.Metadata.Name, llmClient)
	return agt, llmClient, nil
}

// BuildAgentFromDefinition is a convenience function that loads a Definition
// from a YAML file, creates a fully initialized runtime.Agent, and returns
// it along with the LLM client. This is the primary entry point for running
// agents from definition files.
func BuildAgentFromDefinition(defPath, workDir string) (runtime.Agent, llm.LLMClient, error) {
	def, err := agent.LoadDefinition(defPath)
	if err != nil {
		return nil, nil, fmt.Errorf("load definition: %w", err)
	}

	f := NewFactory(workDir)
	agt, llmClient, err := f.CreateFromDefinition(def)
	if err != nil {
		return nil, nil, fmt.Errorf("create agent: %w", err)
	}

	return agt, llmClient, nil
}

// ProfileFromDefinition converts a versioned agent Definition into the legacy
// Profile shape used by Runtime. This keeps CLI execution paths consistent
// while definitions become the public v1 format.
func ProfileFromDefinition(def *agent.Definition) *profile.Profile {
	prof := profile.DefaultProfile()
	prof.Name = def.Metadata.Name
	prof.Role = def.Metadata.Labels["role"]
	prof.LLM.Provider = "litellm"
	prof.LLM.Model = def.Spec.LLM.Model
	prof.LLM.Temperature = def.Spec.LLM.Temperature
	prof.LLM.MaxTokens = def.Spec.LLM.MaxTokens
	prof.Tools.Allow = def.Spec.Tools.Allow
	prof.Tools.DenyCommands = def.Spec.Safety.DenyCommands
	prof.Commands.Test = def.Spec.Commands.Test
	prof.Commands.Lint = def.Spec.Commands.Lint
	prof.Commands.Build = def.Spec.Commands.Build
	prof.Guidance.Architecture = def.Spec.Guidance.Architecture
	prof.Guidance.OutputExpectations = def.Spec.Guidance.OutputExpectations
	if def.Spec.Limits.MaxRetries > 0 {
		prof.Limits.MaxRetries = def.Spec.Limits.MaxRetries
	}
	if def.Spec.Limits.MaxIterations > 0 {
		prof.Limits.MaxIterations = def.Spec.Limits.MaxIterations
	}
	return &prof
}

// AgentRunner executes agents created by the factory.
type AgentRunner struct {
	factory *Factory
}

// NewAgentRunner creates a new AgentRunner.
func NewAgentRunner(factory *Factory) *AgentRunner {
	return &AgentRunner{factory: factory}
}

// RunAgent runs an agent with the given configuration and task description.
func (r *AgentRunner) RunAgent(ctx context.Context, def *AgentDef, taskDesc string) error {
	_, err := r.factory.CreateAgent(def)
	if err != nil {
		return fmt.Errorf("create agent: %w", err)
	}

	fmt.Fprintf(os.Stdout, "Running agent %s (role: %s)\n", def.Name, def.Role)
	fmt.Fprintf(os.Stdout, "  Model: %s\n", def.Profile)
	fmt.Fprintf(os.Stdout, "  Tools: %v\n", def.Tools)
	fmt.Fprintf(os.Stdout, "  Task: %s\n", taskDesc)

	return nil
}
