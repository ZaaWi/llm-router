package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const dnsLabelPattern = `^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`

var ErrPreviousLogsUnavailable = errors.New("No previous terminated container logs available (pod may have 0 restarts)")

var dnsLabel = regexp.MustCompile(dnsLabelPattern)
var podLogNamespaces = []string{"backops", "llm-router", "monitoring"}

type podLogResponse struct {
	Logs      string `json:"logs"`
	Truncated bool   `json:"truncated"`
}

func (s Set) podLogs(ctx context.Context, raw json.RawMessage, limit int) (any, int, error) {
	query, tail, err := podLogArguments(raw)
	if err != nil || limit < 1 {
		return nil, 0, ErrArguments
	}
	tail = min(tail, limit)
	query.Set("tail", strconv.Itoa(tail))
	response, status, err := fetch[podLogResponse](ctx, s.Client, s.Labops+"/api/internal/pods/logs?"+query.Encode())
	if err != nil {
		if query.Get("previous") == "true" && (status == http.StatusBadRequest || status == http.StatusNotFound) {
			return nil, status, ErrPreviousLogsUnavailable
		}
		return nil, status, err
	}
	// Independently cap lines before the MCP output redactor enforces its byte budget.
	response.Logs = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(response.Logs)
	offset := 0
	for line := range strings.SplitAfterSeq(response.Logs, "\n") {
		if line == "" {
			break
		}
		if tail == 0 {
			response.Logs = response.Logs[:offset]
			response.Truncated = true
			break
		}
		offset += len(line)
		tail--
	}
	return response, status, nil
}

func podLogArguments(raw json.RawMessage) (url.Values, int, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return nil, 0, ErrArguments
	}
	query := url.Values{}
	tail := 50
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, 0, ErrArguments
		}
		field, ok := key.(string)
		if !ok || query.Has(field) {
			return nil, 0, ErrArguments
		}
		value, err := dec.Token()
		if err != nil {
			return nil, 0, ErrArguments
		}
		switch field {
		case "namespace", "pod", "container":
			label, ok := value.(string)
			if !ok || !dnsLabel.MatchString(label) {
				return nil, 0, ErrArguments
			}
			query.Set(field, label)
		case "tail":
			number, ok := value.(json.Number)
			if !ok {
				return nil, 0, ErrArguments
			}
			n, err := number.Int64()
			if err != nil || n < 1 || n > 100 {
				return nil, 0, ErrArguments
			}
			tail = int(n)
			query.Set(field, strconv.Itoa(tail))
		case "previous":
			flag, ok := value.(bool)
			if !ok {
				return nil, 0, ErrArguments
			}
			query.Set(field, strconv.FormatBool(flag))
		default:
			return nil, 0, ErrArguments
		}
	}
	if !query.Has("pod") || !slices.Contains(podLogNamespaces, query.Get("namespace")) {
		return nil, 0, ErrArguments
	}
	query.Set("tail", strconv.Itoa(tail))
	return query, tail, nil
}
