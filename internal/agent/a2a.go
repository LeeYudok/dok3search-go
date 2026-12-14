package agent

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/search"
)

// AgentCapabilities describes A2A capabilities.
type AgentCapabilities struct {
	Streaming              bool `json:"streaming"`
	PushNotifications      bool `json:"push_notifications"`
	StateTransitionHistory bool `json:"state_transition_history"`
}

// AgentSkill describes one A2A skill.
type AgentSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

// AgentCard is served at GET /.well-known/agent.json.
type AgentCard struct {
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Version      string            `json:"version"`
	URL          string            `json:"url"`
	MCPEndpoint  string            `json:"mcp_endpoint"`
	Capabilities AgentCapabilities `json:"capabilities"`
	Skills       []AgentSkill      `json:"skills"`
}

// DefaultAgentCard returns the canonical A2A discovery card.
func DefaultAgentCard() AgentCard {
	return AgentCard{
		Name:        "dok3search",
		Description: "Air-gapped document and code knowledge foundation (REST, MCP, A2A)",
		Version:     "0.1.0",
		URL:         "/a2a",
		MCPEndpoint: "/mcp",
		Capabilities: AgentCapabilities{
			Streaming:              false,
			PushNotifications:      false,
			StateTransitionHistory: true,
		},
		Skills: []AgentSkill{
			{
				ID:          "kb_search",
				Name:        "Knowledge Base Search",
				Description: "Search offline docs, code symbols, error codes, and manuals",
				Tags:        []string{"search", "rust", "go", "korean"},
			},
			{
				ID:          "kb_get_document",
				Name:        "Read Document",
				Description: "Retrieve full document metadata and content by document_id",
				Tags:        []string{"document"},
			},
			{
				ID:          "kb_get_section",
				Name:        "Read Section",
				Description: "Retrieve bounded section text by document_id and section_id",
				Tags:        []string{"section"},
			},
		},
	}
}

const maxA2ATasks = 256

type a2aTaskKey struct {
	subject string
	taskID  string
}

// A2AServer handles A2A JSON-RPC 2.0 tasks/send and tasks/get.
type A2AServer struct {
	search *search.Service
	mu     sync.Mutex
	tasks  map[a2aTaskKey]json.RawMessage
	order  []a2aTaskKey
}

// NewA2AServer creates an A2AServer backed by search.Service.
func NewA2AServer(svc *search.Service) *A2AServer {
	return &A2AServer{
		search: svc,
		tasks:  make(map[a2aTaskKey]json.RawMessage),
	}
}

// HandleJSON executes one A2A JSON-RPC 2.0 request under principal.
func (s *A2AServer) HandleJSON(raw string, principal domain.Principal) JSONRPCResponse {
	var env rpcEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return jsonRPCErr(nil, JSONRPCParseError, "invalid JSON payload", nil)
	}
	if env.JSONRPC != "2.0" {
		return jsonRPCErr(env.ID, JSONRPCInvalidRequest, "jsonrpc must be '2.0'", nil)
	}
	if env.Method == "" {
		return jsonRPCErr(env.ID, JSONRPCInvalidRequest, "missing method", nil)
	}
	switch env.Method {
	case "tasks/send":
		return s.handleTasksSend(env.ID, env.Params, principal)
	case "tasks/get":
		return s.handleTasksGet(env.ID, env.Params, principal)
	default:
		return jsonRPCErr(env.ID, JSONRPCMethodNotFound, "unknown A2A method: "+env.Method, nil)
	}
}

func (s *A2AServer) handleTasksSend(id, params json.RawMessage, principal domain.Principal) JSONRPCResponse {
	var p struct {
		ID      string `json:"id"`
		Message struct {
			Parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"message"`
	}
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		return jsonRPCErr(id, JSONRPCInvalidParams, "params.id is required", nil)
	}
	var qParts []string
	for _, part := range p.Message.Parts {
		if strings.TrimSpace(part.Text) != "" {
			qParts = append(qParts, strings.TrimSpace(part.Text))
		}
	}
	query := strings.Join(qParts, " ")
	if query == "" {
		return jsonRPCErr(id, JSONRPCInvalidParams, "params.message.parts[].text is required", nil)
	}

	req := domain.DefaultSearchRequest()
	req.Query = query
	req.Limit = 5
	resp, err := s.search.Search(principal, req)
	if err != nil {
		return jsonRPCErr(id, JSONRPCInternalError, err.Error(), nil)
	}

	type a2aStatus struct {
		State string `json:"state"`
	}
	type a2aPart struct {
		Type string                `json:"type"`
		Data domain.SearchResponse `json:"data"`
	}
	type a2aArtifact struct {
		Name  string    `json:"name"`
		Parts []a2aPart `json:"parts"`
	}
	type a2aTask struct {
		ID        string        `json:"id"`
		Status    a2aStatus     `json:"status"`
		Artifacts []a2aArtifact `json:"artifacts"`
	}
	task := a2aTask{
		ID:     p.ID,
		Status: a2aStatus{State: "completed"},
		Artifacts: []a2aArtifact{
			{
				Name:  "search-results",
				Parts: []a2aPart{{Type: "data", Data: resp}},
			},
		},
	}
	rawTask := rawJSON(task)
	s.storeTask(a2aTaskKey{subject: principal.Subject, taskID: p.ID}, rawTask)
	return JSONRPCResponse{JSONRPC: "2.0", ID: id, Result: rawTask}
}

func (s *A2AServer) handleTasksGet(id, params json.RawMessage, principal domain.Principal) JSONRPCResponse {
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		return jsonRPCErr(id, JSONRPCInvalidParams, "params.id is required", nil)
	}
	s.mu.Lock()
	task, ok := s.tasks[a2aTaskKey{subject: principal.Subject, taskID: p.ID}]
	s.mu.Unlock()
	if !ok {
		return jsonRPCErr(id, JSONRPCInvalidParams, "task not found: "+p.ID, nil)
	}
	return JSONRPCResponse{JSONRPC: "2.0", ID: id, Result: task}
}

func (s *A2AServer) storeTask(key a2aTaskKey, raw json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tasks[key]; !exists {
		if len(s.order) >= maxA2ATasks {
			oldest := s.order[0]
			s.order = s.order[1:]
			delete(s.tasks, oldest)
		}
		s.order = append(s.order, key)
	}
	s.tasks[key] = raw
}
