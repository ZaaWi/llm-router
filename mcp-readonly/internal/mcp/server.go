package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zaawi/llm-router/mcp-readonly/internal/sanitize"
	"github.com/zaawi/llm-router/mcp-readonly/internal/tools"
	"github.com/zaawi/llm-router/mcp-readonly/internal/upstream"
)

const (
	maxRequest    = 16 << 10
	latestVersion = "2025-11-25"
)

type Server struct {
	tokenHash   [32]byte
	tools       tools.Set
	definitions []tools.Definition
	redactor    sanitize.Redactor
	log         *slog.Logger
	active      chan struct{}
	draining    atomic.Bool
	metrics     *metrics
}

func New(token string, set tools.Set, logger *slog.Logger) (*Server, error) {
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("MCP_READONLY_TOKEN must have at least 32 bytes and no whitespace")
	}
	definitions := tools.Definitions()
	return &Server{
		tokenHash:   sha256.Sum256([]byte(token)),
		tools:       set,
		definitions: definitions,
		redactor:    sanitize.New(token),
		log:         logger,
		active:      make(chan struct{}, 8),
		metrics:     newMetrics(definitions),
	}, nil
}

func (s *Server) Drain() { s.draining.Store(true) }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if s.draining.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /metrics", s.metrics.serve)
	mux.HandleFunc("/mcp", s.serve)
	return mux
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func write(w http.ResponseWriter, status int, id json.RawMessage, result any, failure *rpcError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response{"2.0", id, result, failure})
}

func reject(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	write(w, status, id, nil, &rpcError{code, message})
}

func protocolSupported(version string) bool {
	switch version {
	case "2025-03-26", "2025-06-18", latestVersion:
		return true
	default:
		return false
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 || !s.authorized(auth[0]) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="mcp-readonly"`)
		reject(w, http.StatusUnauthorized, nil, -32001, "Unauthorized")
		return
	}
	// This endpoint is server-to-server. Browser origins are never trusted.
	if len(r.Header.Values("Origin")) != 0 {
		reject(w, http.StatusForbidden, nil, -32003, "Origin forbidden")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		reject(w, http.StatusMethodNotAllowed, nil, -32600, "Method not allowed")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		reject(w, http.StatusUnsupportedMediaType, nil, -32600, "Expected application/json")
		return
	}
	if version := r.Header.Get("MCP-Protocol-Version"); version != "" && !protocolSupported(version) {
		reject(w, http.StatusBadRequest, nil, -32600, "Unsupported MCP protocol version")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		reject(w, http.StatusRequestEntityTooLarge, nil, -32600, "Request too large")
		return
	}
	if err != nil || !json.Valid(raw) {
		reject(w, http.StatusBadRequest, nil, -32700, "Parse error")
		return
	}
	var req request
	if json.Unmarshal(raw, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" || !validID(req.ID) {
		reject(w, http.StatusBadRequest, nil, -32600, "Invalid request")
		return
	}
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) != nil || params.ProtocolVersion == "" {
			reject(w, http.StatusOK, req.ID, -32602, "Invalid initialize parameters")
			return
		}
		if !protocolSupported(params.ProtocolVersion) {
			params.ProtocolVersion = latestVersion
		}
		write(w, http.StatusOK, req.ID, map[string]any{
			"protocolVersion": params.ProtocolVersion,
			"serverInfo":      map[string]string{"name": "mcp-readonly", "version": "1.0.0"},
			"capabilities":    map[string]any{"tools": struct{}{}},
		}, nil)
	case "ping":
		write(w, http.StatusOK, req.ID, struct{}{}, nil)
	case "tools/list":
		write(w, http.StatusOK, req.ID, map[string]any{"tools": s.definitions}, nil)
	case "tools/call":
		s.call(w, r, req)
	default:
		reject(w, http.StatusOK, req.ID, -32601, "Method not found")
	}
}

func (s *Server) authorized(header string) bool {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	hash := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(hash[:], s.tokenHash[:]) == 1
}

func validID(raw json.RawMessage) bool {
	if raw == nil {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	t, err := dec.Token()
	switch t.(type) {
	case string, json.Number:
		return err == nil
	default:
		return false
	}
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

func (s *Server) call(w http.ResponseWriter, r *http.Request, req request) {
	start := time.Now()
	name, code := "unknown", ""
	status, size, redactions := 0, 0, 0
	truncated := false
	requestID := rand.Text()
	w.Header().Set("X-Request-ID", requestID)
	defer func() {
		elapsed := time.Since(start)
		s.metrics.observe(name, elapsed, code != "", redactions, truncated)
		s.log.Info("tool call", "request_id", requestID, "tool", name, "duration_ms", elapsed.Milliseconds(),
			"upstream_status", status, "bytes_out", size, "truncated", truncated, "error_code", code)
	}()
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      json.RawMessage `json:"_meta"`
	}
	dec := json.NewDecoder(bytes.NewReader(req.Params))
	dec.DisallowUnknownFields()
	if dec.Decode(&params) != nil || params.Name == "" {
		code = "invalid_params"
		reject(w, http.StatusOK, req.ID, -32602, "Invalid tool parameters")
		return
	}
	if _, known := s.metrics.tools[params.Name]; !known || params.Name == "unknown" {
		code = "unknown_tool"
		reject(w, http.StatusOK, req.ID, -32602, "Unknown tool")
		return
	}
	name = params.Name
	select {
	case s.active <- struct{}{}:
		defer func() { <-s.active }()
	default:
		code = "busy"
		reject(w, http.StatusServiceUnavailable, req.ID, -32000, "Server busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8500*time.Millisecond)
	defer cancel()
	value, upstreamStatus, err := s.tools.Call(ctx, name, params.Arguments)
	status = upstreamStatus
	switch {
	case errors.Is(err, tools.ErrArguments):
		code = "invalid_arguments"
		reject(w, http.StatusOK, req.ID, -32602, "Invalid tool arguments")
		return
	case err != nil:
		var failure *upstream.Failure
		code = "tool_failed"
		if errors.As(err, &failure) {
			code = failure.Code
		}
		result := toolResult{[]content{{"text", "Unable to read upstream telemetry (" + code + ")."}}, true}
		encoded, _ := json.Marshal(result)
		size = len(encoded)
		write(w, http.StatusOK, req.ID, json.RawMessage(encoded), nil)
	default:
		rendition, count, clipped, err := s.redactor.Output(value)
		if err != nil {
			code = "output_error"
			reject(w, http.StatusOK, req.ID, -32603, "Internal error")
			return
		}
		redactions, truncated = count, clipped
		encoded, _ := json.Marshal(toolResult{Content: []content{{"text", rendition}}})
		size = len(encoded)
		write(w, http.StatusOK, req.ID, json.RawMessage(encoded), nil)
	}
}
