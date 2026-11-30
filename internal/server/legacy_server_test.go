package server

import (
	"context"
	"net/http"

	"github.com/hakobune8/arun/internal/agent"
	"github.com/hakobune8/arun/internal/embedding"
	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/runtime"
	"github.com/hakobune8/arun/internal/sandbox"
	"github.com/hakobune8/arun/internal/search"
)

// Historical 1.x handler tests use this mux. The shipping server has no legacy entry point.
func newLegacyTestServer(port int) *Server {
	s := NewServer(port)
	s.search = search.NewService(newVectorStore(), embedding.NewLiteLLMEmbedder())
	s.agentReg = agent.DefaultRegistry()
	s.llmClient = llm.NewLiteLLMClient(llm.DefaultConfig())
	s.sandbox = sandbox.NewLocalSandbox(".")
	s.runtimeCfg = &runtime.Config{}
	s.llmSettings = loadLLMSettings()
	s.activeRuns = make(map[string]context.CancelFunc)
	s.canceledRun = make(map[string]bool)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/agents", s.handleAgents)
	mux.HandleFunc("/api/agents/repository", s.handleRepositoryAgents)
	mux.HandleFunc("/api/settings/llm", s.handleLLMSettings)
	mux.HandleFunc("/api/audit", s.handleAudit)
	mux.HandleFunc("/api/notifications", s.handleNotifications)
	mux.HandleFunc("/api/notifications/", s.handleNotificationDetail)
	mux.HandleFunc("/api/storage", s.handleStorage)
	mux.HandleFunc("/api/storage/", s.handleStorageDetail)
	mux.HandleFunc("/api/runs", s.handleRuns)
	mux.HandleFunc("/api/runs/", s.handleRunDetail)
	mux.HandleFunc("/api/search", s.handleSearch)
	mux.HandleFunc("/api/repository-memory", s.handleRepositoryMemory)
	mux.HandleFunc("/api/repository-memory/", s.handleRepositoryMemoryItem)
	mux.HandleFunc("/api/repository-guidelines", s.handleRepositoryGuidelines)
	mux.HandleFunc("/api/repository-guidelines/", s.handleRepositoryGuidelineItem)
	mux.HandleFunc("/api/github/", s.handleGitHub)
	mux.HandleFunc("/api/orchestrate/templates", s.handleOrchestrateTemplates)
	mux.HandleFunc("/api/orchestrate/recommend", s.handleOrchestrateRecommend)
	mux.HandleFunc("/api/orchestrate/from-issue", s.handleOrchestrateFromIssue)
	mux.HandleFunc("/api/orchestrate", s.handleOrchestrate)
	mux.HandleFunc("/api/orchestrates", s.handleOrchestrates)
	mux.HandleFunc("/api/orchestrates/", s.handleOrchestrateDetail)
	mux.HandleFunc("/api/schedules", s.handleSchedules)
	mux.HandleFunc("/api/schedules/", s.handleScheduleDetail)
	mux.Handle("/", s.server.Handler)
	s.server.Handler = mux
	return s
}
