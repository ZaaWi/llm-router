package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zaawi/llm-router/ai-control/internal/config"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

type Client struct {
	Usage        func(int64, int64)
	ToolsUsed    func([]string)
	Profile      *db.MCPProfile
	Progress     func(context.Context, Progress)
	Base         string
	StallTimeout time.Duration
	Auth         transport.Auth
}

type Progress struct {
	Session   string
	Event     *db.OpenCodeEvent
	In, Out   int64
	HasTokens bool
	Tools     []string
}

func (c Client) Health(ctx context.Context) error {
	var h struct{ Healthy bool }
	if c.Auth.Do(ctx, "GET", c.Base+"/global/health", nil, &h) != nil || !h.Healthy {
		return transport.ErrUpstream
	}
	return nil
}

var sessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// OpenCode caches failed MCP connections. A profile can initially be missing
// while the MCP pod receives an updated ConfigMap projection.
func (c Client) ensureMCP(ctx context.Context) error {
	if c.Profile == nil || len(c.Profile.AllowedTools) == 0 {
		return nil
	}
	name := serverName(c.Profile)
	var statuses map[string]struct{ Status string }
	check := func() bool {
		return c.Auth.Do(ctx, "GET", c.Base+"/mcp", nil, &statuses) == nil && statuses[name].Status == "connected"
	}
	if check() {
		return nil
	}
	if err := c.Auth.Do(ctx, "POST", c.Base+"/mcp/"+name+"/connect", nil, nil); err == nil && check() {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("OpenCode tool profile connection unavailable")
}

func (c Client) Run(ctx context.Context, provider, model, prompt, system string) (string, string, *db.OpenCodeEvent, error) {
	if err := c.ensureMCP(ctx); err != nil {
		return "", "", nil, err
	}
	var s struct{ ID string }
	if err := c.Auth.Do(ctx, "POST", c.Base+"/session", map[string]any{"title": "AI task", "permission": sessionRules(c.Profile)}, &s); err != nil {
		return "", "", nil, fmt.Errorf("OpenCode session creation: %w", c.safeHTTPError(err))
	}
	if len(s.ID) > 128 || !sessionID.MatchString(s.ID) || c.Auth.Redact(s.ID) != s.ID {
		return "", "", nil, transport.ErrUpstream
	}
	base := c.Base + "/session/" + s.ID
	promptCtx, cancelPrompt := context.WithCancelCause(ctx)
	defer cancelPrompt(nil)
	streamCtx, stopStream := context.WithCancel(ctx)
	ready := make(chan error, 1)
	stepFinished := make(chan struct{}, 1)
	activity := make(chan struct{}, 1)
	done := make(chan watchResult, 1)
	result := done
	completed := false
	defer func() {
		stopStream()
		if result != nil {
			<-result
		}
		if !completed {
			abort, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_ = c.Auth.Do(abort, "POST", base+"/abort", nil, nil)
		}
	}()
	if c.Progress != nil {
		c.Progress(streamCtx, Progress{Session: s.ID})
	}
	go func() { done <- c.watch(streamCtx, func() { cancelPrompt(nil) }, s.ID, ready, stepFinished, activity) }()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case err := <-ready:
		if err != nil {
			return "", s.ID, nil, fmt.Errorf("OpenCode event stream: %w", err)
		}
	case <-ctx.Done():
		return "", s.ID, nil, ctx.Err()
	case <-timer.C:
		return "", s.ID, nil, errors.New("OpenCode event stream did not connect")
	}
	var reply struct {
		Info struct {
			Tokens *struct{ Input, Output int64 }
			Error  *assistantError
		}
		Parts []part
	}
	timeout := c.StallTimeout
	if timeout <= 0 {
		timeout = config.DefaultOpenCodeStallTimeout
	}
	stalled := fmt.Errorf("OpenCode stalled: no meaningful progress for %s", timeout)
	go func() {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case <-activity:
				timer.Reset(timeout)
			case <-timer.C:
				select {
				case <-activity:
					timer.Reset(timeout)
				default:
					cancelPrompt(stalled)
					return
				}
			case <-promptCtx.Done():
				return
			}
		}
	}()
	payload := map[string]any{
		"model": map[string]string{"providerID": provider, "modelID": model},
		"agent": agentName(c.Profile),
		"parts": []map[string]string{{"type": "text", "text": prompt}},
	}
	if system != "" {
		payload["system"] = system
	}
	err := c.Auth.Do(promptCtx, "POST", base+"/message", payload, &reply)
	cause := context.Cause(promptCtx)
	cancelPrompt(nil)
	var replyStepFinish bool
	for _, p := range reply.Parts {
		if p.Type == "step-finish" {
			replyStepFinish = true
		}
	}
	if err == nil && reply.Info.Error == nil && !replyStepFinish {
		drain := time.NewTimer(150 * time.Millisecond)
		select {
		case <-stepFinished:
		case <-ctx.Done():
		case <-drain.C:
		}
		drain.Stop()
	}
	stopStream()
	res := <-done
	result = nil
	hadSSEStepTokens := res.sawStepTokens
	last := res.last
	for _, p := range reply.Parts {
		c.recordTool(&res, p)
		if d := c.toolEvent(p); blocked(d) || d != nil && (last == nil || last.Type == "step-finish" && d.Status == "error") {
			last = d
		} else if p.Type == "step-finish" && p.Tokens != nil {
			if p.ID != "" || !hadSSEStepTokens {
				res.addStepTokens(p.ID, p.Tokens)
			}
		}
	}
	if err == nil && reply.Info.Error == nil && !blocked(last) && replyStepFinish && !diagnostic(last) && (last == nil || last.Status != "error") {
		last = &db.OpenCodeEvent{Type: "step-finish"}
	}
	if c.ToolsUsed != nil {
		c.ToolsUsed(res.tools)
	}
	if c.Usage != nil {
		if res.sawStepTokens {
			c.Usage(res.in, res.out)
		} else if err == nil && reply.Info.Tokens != nil {
			c.Usage(reply.Info.Tokens.Input, reply.Info.Tokens.Output)
		}
	}
	if blocked(last) {
		return "", s.ID, last, errors.New("OpenCode tool blocked by headless permission policy")
	}
	if res.failure != nil {
		return "", s.ID, res.last, res.failure
	}
	if err != nil {
		err = c.safeHTTPError(err)
		if cause == stalled {
			err = stalled
			if !diagnostic(last) {
				last = &db.OpenCodeEvent{Type: "session.message", Status: "stalled", Message: stalled.Error()}
			}
		} else if !diagnostic(last) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			last = &db.OpenCodeEvent{Type: "session.message", Status: "error", Message: c.safeErrorDetail(err.Error())}
		}
		return "", s.ID, last, err
	}
	if reply.Info.Error != nil {
		last = c.errorEvent("message.updated", reply.Info.Error)
		return "", s.ID, last, eventError(last)
	}
	var text string
	for _, p := range reply.Parts {
		if p.Type == "text" {
			text += p.Text
		}
	}
	if text == "" {
		return "", s.ID, last, transport.ErrUpstream
	}
	completed = true
	return c.Auth.Redact(text), s.ID, last, nil
}

func (c Client) safeErrorDetail(raw string) string {
	line, _, _ := strings.Cut(raw, "\n")
	line, _, _ = strings.Cut(line, "\r")
	line = strings.Join(strings.Fields(c.Auth.Redact(line)), " ")
	if len(line) <= 240 {
		return line
	}
	end := 237
	for end > 0 && !utf8.RuneStart(line[end]) {
		end--
	}
	return line[:end] + "..."
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func errorString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func (c Client) parseHTTPErrorBody(raw []byte) string {
	var payload map[string]json.RawMessage
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	var data, nestedError map[string]json.RawMessage
	_ = json.Unmarshal(payload["data"], &data)
	_ = json.Unmarshal(payload["error"], &nestedError)
	var code string
	for _, candidate := range []json.RawMessage{payload["name"], payload["_tag"], payload["code"], nestedError["name"], nestedError["code"]} {
		if valid := c.name(errorString(candidate)); valid != "" {
			code = valid
			break
		}
	}
	msg := firstNonEmpty(errorString(data["message"]), errorString(payload["message"]), errorString(nestedError["message"]), errorString(payload["error"]))
	if msg == "" {
		pid := firstNonEmpty(errorString(data["providerID"]), errorString(payload["providerID"]))
		mid := firstNonEmpty(errorString(data["modelID"]), errorString(payload["modelID"]))
		if code == "ProviderModelNotFoundError" && db.ValidID(mid) {
			if pid != "" && db.ValidID(pid) {
				msg = "Model not found: " + pid + "/" + mid
			} else {
				msg = "Model not found: " + mid
			}
		} else if pid != "" && db.ValidID(pid) {
			msg = "Provider error: " + pid
		}
	}
	detail := c.safeErrorDetail(msg)
	if code == "UnknownError" && detail != "" {
		if prefix, _, ok := strings.Cut(detail, ":"); ok && c.name(strings.TrimSpace(prefix)) != "" {
			return detail
		}
	}
	switch {
	case code != "" && detail != "":
		if strings.HasPrefix(detail, code+":") {
			return detail
		}
		return code + ": " + detail
	case code != "":
		return code
	default:
		return detail
	}
}

func (c Client) safeHTTPError(err error) error {
	var respErr transport.HTTPResponseError
	if errors.As(err, &respErr) {
		detail := c.parseHTTPErrorBody(respErr.Body)
		if detail == "" {
			detail = c.safeErrorDetail(respErr.Detail)
		}
		if detail != "" {
			return fmt.Errorf("%w %s", respErr.Status, detail)
		}
		return respErr.Status
	}
	var status transport.HTTPError
	if errors.As(err, &status) {
		return status
	}
	return err
}

func Generate(aliases, free []string, profiles ...db.MCPProfile) map[string]any {
	models := map[string]any{}
	for _, name := range aliases {
		models[name] = map[string]string{"name": name}
	}
	providers := map[string]any{
		"gateway": map[string]any{
			"npm":  "@ai-sdk/openai-compatible",
			"name": "LiteLLM",
			"options": map[string]string{
				"baseURL": config.Gateway + "/v1",
				"apiKey":  "{env:LITELLM_INFERENCE_KEY}",
			},
			"models": models,
		},
	}
	enabled := []string{"gateway"}
	if len(free) > 0 {
		providers["opencode"] = map[string]any{"whitelist": free}
		enabled = append(enabled, "opencode")
	}
	result := map[string]any{"$schema": "https://opencode.ai/config.json", "enabled_providers": enabled, "provider": providers}
	result["permission"] = map[string]any{
		"*": "allow", "bash": "deny", "external_directory": "deny", "doom_loop": "deny",
		"question": "deny", "plan_enter": "deny", "plan_exit": "deny",
		"read": map[string]string{"*.env": "deny", "*.env.*": "deny", "*.env.example": "allow"},
	}
	if len(aliases) > 0 {
		preferred := aliases[0]
		for _, alias := range aliases {
			if alias == "local-fast" {
				preferred = alias
			}
		}
		result["model"] = "gateway/" + preferred
	}
	// Background model calls would escape task deadlines and routing policy.
	agents := map[string]any{"title": map[string]bool{"disable": true}, "summary": map[string]bool{"disable": true}}
	agents[agentName(nil)] = profileAgent(nil)
	if url := strings.TrimRight(os.Getenv("OPENCODE_MCP_READONLY_URL"), "/"); url != "" {
		servers := map[string]any{}
		for i := range profiles {
			p := &profiles[i]
			agents[agentName(p)] = profileAgent(p)
			servers[serverName(p)] = map[string]any{
				"type": "remote", "url": url + "/" + p.Name, "enabled": true, "oauth": false, "timeout": 10000,
				"headers": map[string]string{
					"Authorization":          "Bearer {env:MCP_READONLY_TOKEN}",
					"X-MCP-Profile-Revision": p.Revision(),
				},
			}
		}
		if len(servers) > 0 {
			result["mcp"] = servers
		}
	}
	result["agent"] = agents
	return result
}

func serverName(p *db.MCPProfile) string { return "mcp_" + p.Name }
func agentName(p *db.MCPProfile) string {
	if p == nil {
		return "ai-task-none"
	}
	return "ai-task-" + p.Name + "-" + p.Revision()
}

type permissionRule struct {
	Permission string `json:"permission"`
	Pattern    string `json:"pattern"`
	Action     string `json:"action"`
}

func sessionRules(p *db.MCPProfile) []permissionRule {
	rules := []permissionRule{{"*", "*", "deny"}, {"bash", "*", "deny"}, {"external_directory", "*", "deny"}}
	if p != nil {
		for _, tool := range p.AllowedTools {
			rules = append(rules, permissionRule{serverName(p) + "_" + tool, "*", "allow"})
		}
	}
	return rules
}

func profileAgent(p *db.MCPProfile) map[string]any {
	permission := map[string]string{}
	for _, rule := range sessionRules(p) {
		permission[rule.Permission] = rule.Action
	}
	return map[string]any{"mode": "primary", "permission": permission}
}

// Only completed calls to known profile tools enter the audit history.
func (c Client) recordTool(r *watchResult, p part) {
	if c.Profile == nil || p.Type != "tool" || p.State.Status != "completed" {
		return
	}
	tool, ok := strings.CutPrefix(p.Tool, serverName(c.Profile)+"_")
	if ok && slices.Contains(c.Profile.AllowedTools, tool) && !slices.Contains(r.tools, tool) {
		r.tools = append(r.tools, tool)
	}
}
