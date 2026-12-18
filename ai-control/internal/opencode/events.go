package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"github.com/zaawi/llm-router/ai-control/internal/db"
)

type part struct {
	Type, Text, SessionID, CallID, Tool string
	State                               struct {
		Status, Error string
		Input         struct {
			FilePath, Path, Workdir, Command string
		}
	}
}

type event struct {
	Type       string
	Properties struct {
		SessionID, Permission string
		Patterns              []string
		Tool                  struct{ CallID string }
		Part                  part
	}
}

var eventName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$`)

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
	for _, dir := range []string{"/workspace", "/etc", "/root", "/home", "/tmp", "/var", "/proc", "/run", "/usr"} {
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
				var parsed []struct{ Permission, Action string }
				if json.Unmarshal([]byte("["+data), &parsed) == nil {
					for _, rule := range parsed {
						if rule.Action == "deny" {
							d.Permission = c.name(rule.Permission)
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
	for _, field := range []string{d.Permission, d.Status, d.Target} {
		if field != "" {
			msg += " · " + field
		}
	}
	return msg
}

func blocked(d *db.OpenCodeEvent) bool {
	return d != nil && (d.Status == "denied" || d.Type == "permission.asked" || d.Type == "question.asked")
}

func (c Client) watch(ctx context.Context, cancelPrompt context.CancelFunc, id string, ready chan<- error) *db.OpenCodeEvent {
	body, err := c.Auth.Stream(ctx, c.Base+"/event")
	if err != nil {
		ready <- err
		return nil
	}
	defer body.Close()
	ready <- nil
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), 12<<20)
	var last *db.OpenCodeEvent
	calls := map[string]*db.OpenCodeEvent{}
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
		switch e.Type {
		case "message.part.updated":
			if p.Part.SessionID != id {
				continue
			}
			if d := c.toolEvent(p.Part); d != nil {
				last = d
				switch d.Status {
				case "pending", "running":
					calls[p.Part.CallID] = d
				default:
					delete(calls, p.Part.CallID)
				}
			} else if p.Part.Type == "step-start" || p.Part.Type == "step-finish" {
				last = &db.OpenCodeEvent{Type: p.Part.Type}
			}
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
			last = d
		case "session.error":
			if p.SessionID == id && last == nil {
				last = &db.OpenCodeEvent{Type: e.Type, Status: "error"}
			}
		}
		if blocked(last) {
			cancelPrompt()
			return last
		}
	}
	return last
}
