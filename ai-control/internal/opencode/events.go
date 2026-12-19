package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

type tokenUsage struct {
	Input  int64
	Output int64
}

type part struct {
	ID, Type, Text, SessionID, CallID, Tool string
	Tokens                                  *tokenUsage
	State                                   struct {
		Status, Error string
		Input         struct {
			FilePath, Path, Workdir, Command string
		}
	}
}

type assistantError struct {
	Name string
	Data struct {
		Message     string
		StatusCode  int
		IsRetryable bool
	}
}

type event struct {
	Type       string
	Properties struct {
		SessionID, Permission, Delta string
		Error                        *assistantError
		Info                         struct {
			SessionID string
			Error     *assistantError
		}
		Status struct {
			Type, Message string
			Attempt       *int
			Next          *int64
			Action        *db.OpenCodeRetryAction
		}
		Patterns []string
		Tool     struct{ CallID string }
		Part     part
	}
}

var eventName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$`)
var targetDirs = [...]string{"/workspace", "/etc", "/root", "/home", "/tmp", "/var", "/proc", "/run", "/usr", "/sys", "/dev", "/opt"}

func (c Client) name(s string) string {
	if eventName.MatchString(s) && c.Auth.Redact(s) == s {
		return s
	}
	return ""
}

func target(file, command string) string {
	if command != "" {
		words := strings.Fields(command)
		if len(words) > 0 {
			switch words[0] {
			case "cat", "find", "git", "grep", "ls", "rg", "sed", "stat", "head", "tail", "pwd", "echo", "curl", "kubectl", "go":
				return words[0] + " (arguments omitted)"
			}
		}
		return "shell command (arguments omitted)"
	}
	if file == "" {
		return ""
	}
	p := path.Clean(file)
	for _, dir := range targetDirs {
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return dir + "/…"
		}
	}
	if path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") {
		return "outside workspace"
	}
	return "workspace-relative path"
}

const deniedRule = "The user has specified a rule which prevents you from using this specific tool call."

func deniedPattern(pattern string) string {
	p := strings.TrimSpace(pattern)
	if p == "" || p == "*" {
		return ""
	}
	p = path.Clean(strings.TrimSuffix(p, "*"))
	for _, dir := range targetDirs {
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return dir + "/*"
		}
	}
	if path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") {
		return "outside workspace"
	}
	return ""
}

func (c Client) toolEvent(p part) *db.OpenCodeEvent {
	if p.Type != "tool" {
		return nil
	}
	switch p.State.Status {
	case "pending", "running", "completed", "error":
	default:
		return nil
	}
	input := p.State.Input
	d := &db.OpenCodeEvent{
		Type: "message.part.updated", Status: p.State.Status, Tool: c.name(p.Tool),
		Target: target(input.FilePath, input.Command),
	}
	if d.Target == "" {
		d.Target = target(input.Path, "")
	}
	if d.Target == "" {
		d.Target = target(input.Workdir, "")
	}
	if p.State.Status == "error" {
		if _, rules, ok := strings.Cut(p.State.Error, deniedRule); ok {
			d.Status = "denied"
			if _, data, hasRules := strings.Cut(rules, "["); hasRules {
				var parsed []struct{ Permission, Pattern, Action string }
				if json.NewDecoder(strings.NewReader("["+data)).Decode(&parsed) == nil {
					for _, rule := range parsed {
						if rule.Action == "deny" {
							if permission := c.name(rule.Permission); permission != "" {
								d.Permission = permission
							}
							if rule.Permission == "external_directory" {
								if pat := deniedPattern(rule.Pattern); pat != "" {
									d.Target = pat
								}
							}
						}
					}
				}
			}
			if d.Permission == "external_directory" && input.Command != "" && d.Target != "outside workspace" && !strings.HasSuffix(d.Target, "/*") {
				for _, tok := range strings.Fields(input.Command) {
					clean := strings.Trim(tok, `"'()[]{}<>;,|&`)
					if strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
						if pat := deniedPattern(clean); pat != "" {
							d.Target = pat
							break
						}
					}
				}
			}
		}
	}
	return d
}

func Describe(d *db.OpenCodeEvent) string {
	if d == nil {
		return ""
	}
	msg := "OpenCode last event: " + d.Type
	if d.Tool != "" {
		msg += " · tool " + d.Tool
	}
	for _, field := range []string{d.Permission, d.Status, d.Target, d.ErrorName, d.Message} {
		if field != "" {
			msg += " · " + field
		}
	}
	return msg
}

func blocked(d *db.OpenCodeEvent) bool {
	return d != nil && (d.Status == "denied" || d.Type == "permission.asked" || d.Type == "question.asked")
}

type watchResult struct {
	last          *db.OpenCodeEvent
	failure       error
	steps         map[string]tokenUsage
	in            int64
	out           int64
	sawStepTokens bool
	tools         []string
}

func (r *watchResult) addStepTokens(id string, t *tokenUsage) {
	if t == nil || t.Input <= 0 && t.Output <= 0 {
		return
	}
	r.sawStepTokens = true
	in := max(int64(0), t.Input)
	out := max(int64(0), t.Output)
	if id == "" {
		r.in += in
		r.out += out
		return
	}
	if r.steps == nil {
		r.steps = map[string]tokenUsage{}
	}
	prev := r.steps[id]
	if in > prev.Input {
		r.in += in - prev.Input
		prev.Input = in
	}
	if out > prev.Output {
		r.out += out - prev.Output
		prev.Output = out
	}
	r.steps[id] = prev
}

func (c Client) watch(ctx context.Context, cancelPrompt context.CancelFunc, id string, ready chan<- error, stepFinished, activity chan<- struct{}) watchResult {
	body, err := c.Auth.Stream(ctx, c.Base+"/event")
	if err != nil {
		ready <- err
		return watchResult{}
	}
	defer body.Close()
	ready <- nil
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), 12<<20)
	var res watchResult
	calls := map[string]*db.OpenCodeEvent{}
	partProgress := map[string]int{}
	toolProgress := map[string]string{}
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var e event
		if json.Unmarshal([]byte(data), &e) != nil {
			continue
		}
		p := e.Properties
		previous := res.last
		var next *db.OpenCodeEvent
		var progressed bool
		switch e.Type {
		case "message.part.updated":
			if p.Part.SessionID != id {
				continue
			}
			c.recordTool(&res, p.Part)
			if d := c.toolEvent(p.Part); d != nil {
				next = d
				progressed = toolProgress[p.Part.CallID] != d.Status
				toolProgress[p.Part.CallID] = d.Status
				switch d.Status {
				case "pending", "running":
					calls[p.Part.CallID] = d
				default:
					delete(calls, p.Part.CallID)
				}
			} else if p.Part.Type == "step-start" || p.Part.Type == "step-finish" {
				next = &db.OpenCodeEvent{Type: p.Part.Type}
				step := p.Part.Type + ":" + p.Part.ID
				progressed = partProgress[step] == 0
				partProgress[step] = 1
				if p.Part.Type == "step-finish" {
					in, out := res.in, res.out
					res.addStepTokens(p.Part.ID, p.Part.Tokens)
					progressed = progressed || res.in != in || res.out != out
					select {
					case stepFinished <- struct{}{}:
					default:
					}
				}
			} else if p.Part.Type == "text" || p.Part.Type == "reasoning" {
				length := len(p.Part.Text)
				progressed = length > partProgress[p.Part.ID]
				partProgress[p.Part.ID] = max(partProgress[p.Part.ID], length)
			}
		case "message.part.delta":
			progressed = p.SessionID == id && p.Delta != ""
		case "permission.asked", "question.asked":
			if p.SessionID != id {
				continue
			}
			d := &db.OpenCodeEvent{Type: e.Type, Status: "pending", Permission: c.name(p.Permission)}
			if tool := calls[p.Tool.CallID]; tool != nil {
				d.Tool, d.Target = tool.Tool, tool.Target
			}
			if len(p.Patterns) > 0 && p.Permission == "external_directory" {
				d.Target = target(p.Patterns[0], "")
			}
			next = d
		case "session.status":
			if p.SessionID != id || p.Status.Type != "retry" {
				continue
			}
			next = &db.OpenCodeEvent{
				Type: e.Type, Status: "retry", Message: c.safeErrorDetail(p.Status.Message),
				Attempt: p.Status.Attempt, Next: p.Status.Next,
			}
			if action := p.Status.Action; action != nil {
				next.Action = &db.OpenCodeRetryAction{
					Reason: c.safeErrorDetail(action.Reason), Provider: c.name(action.Provider),
					Title: c.safeErrorDetail(action.Title), Message: c.safeErrorDetail(action.Message),
					Label: c.safeErrorDetail(action.Label),
				}
			}
			if quotaRefusal(next.Message) || next.Action != nil && (quotaRefusal(next.Action.Message) || quotaRefusal(next.Action.Title)) {
				res.failure = eventError(next)
			}
		case "session.error":
			if p.SessionID != id {
				continue
			}
			next = c.errorEvent(e.Type, p.Error)
			if p.Error == nil || !p.Error.Data.IsRetryable || quotaRefusal(next.Message) {
				res.failure = eventError(next)
			}
		case "message.updated":
			if p.Info.SessionID != id || p.Info.Error == nil {
				continue
			}
			next = c.errorEvent(e.Type, p.Info.Error)
			if !p.Info.Error.Data.IsRetryable || quotaRefusal(next.Message) {
				res.failure = eventError(next)
			}
		}
		if progressed {
			select {
			case activity <- struct{}{}:
			default:
			}
		}
		if next != nil && (!diagnostic(res.last) || diagnostic(next) || blocked(next)) {
			res.last = next
		}
		stop := res.failure != nil || blocked(res.last)
		if stop {
			cancelPrompt()
		}
		if c.Progress != nil && res.last != previous {
			c.Progress(ctx, Progress{Session: id, Event: res.last, In: res.in, Out: res.out, HasTokens: res.sawStepTokens, Tools: slices.Clone(res.tools)})
		}
		if stop {
			return res
		}
	}
	return res
}

func diagnostic(event *db.OpenCodeEvent) bool {
	return event != nil && (event.Type == "session.error" || event.Type == "message.updated" || event.Status == "retry")
}

func quotaRefusal(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "free usage limit reached") ||
		strings.Contains(message, "insufficient_quota") ||
		strings.Contains(message, "quota exceeded") ||
		strings.Contains(message, "exceeded your current quota")
}

func (c Client) errorEvent(eventType string, e *assistantError) *db.OpenCodeEvent {
	d := &db.OpenCodeEvent{Type: eventType, Status: "error"}
	if e != nil {
		d.ErrorName = c.name(e.Name)
		d.Message = c.safeErrorDetail(e.Data.Message)
		d.StatusCode = e.Data.StatusCode
	}
	return d
}

func eventError(d *db.OpenCodeEvent) error {
	msg := "OpenCode assistant error"
	if d.Status == "retry" {
		msg = "OpenCode provider refused the request"
	}
	if d.ErrorName != "" {
		msg += " (" + d.ErrorName + ")"
	}
	detail := d.Message
	if d.Action != nil && !quotaRefusal(detail) {
		detail = firstNonEmpty(d.Action.Message, d.Action.Title, detail)
	}
	if detail != "" {
		msg += ": " + detail
	}
	if d.StatusCode != 0 {
		return fmt.Errorf("%w %s", transport.HTTPError(d.StatusCode), msg)
	}
	return errors.New(msg)
}
