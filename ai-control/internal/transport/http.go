package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"io"
	"net/http"
	"strings"
	"time"
)

// Cluster traffic, especially Class A prompts, must never use an environment proxy.
var client = &http.Client{
	Transport:     &http.Transport{IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second},
	Timeout:       16 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var ErrUpstream = errors.New("upstream request failed")

// HTTPError carries only the status, never headers, URLs or provider data.
type HTTPError int

func (e HTTPError) Error() string {
	return fmt.Sprintf("Upstream HTTP %d (%s).", int(e), http.StatusText(int(e)))
}

// HTTPResponseError carries the status plus a bounded raw body for callers that
// perform structured, sanitized error parsing. Raw bodies are never exposed by Error().
type HTTPResponseError struct {
	Status HTTPError
	Body   []byte
	Detail string
}

func (e HTTPResponseError) Error() string {
	if e.Detail != "" {
		return e.Status.Error() + " " + e.Detail
	}
	return e.Status.Error()
}

func (e HTTPResponseError) Unwrap() error {
	return e.Status
}

type Auth struct{ Bearer, User, Password, GoogleAPIKey string }

// Upstream errors expose only the status and a sanitized message.
func (a Auth) Do(ctx context.Context, method, url string, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return ErrUpstream
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, &body)
	if err != nil {
		return ErrUpstream
	}
	req.Header.Set("Content-Type", "application/json")
	a.authorize(req)
	resp, err := client.Do(req)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		status := HTTPError(resp.StatusCode)
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		var body struct{ Error struct{ Message string } }
		var detail string
		if json.Unmarshal(raw, &body) == nil && body.Error.Message != "" {
			detail = a.Redact(body.Error.Message)
		}
		return HTTPResponseError{Status: status, Body: raw, Detail: detail}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 12<<20+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || len(data) > 12<<20 || (out != nil && json.Unmarshal(data, out) != nil) {
		return ErrUpstream
	}
	return nil
}

func (a Auth) Redact(text string) string {
	for _, key := range []string{a.GoogleAPIKey, a.Password, a.Bearer} {
		if key != "" {
			text = strings.ReplaceAll(text, key, "[redacted]")
		}
	}
	return db.Clean(text)
}

func (a Auth) authorize(req *http.Request) {
	if a.GoogleAPIKey != "" {
		req.Header.Set("x-goog-api-key", a.GoogleAPIKey)
	}
	if a.User != "" {
		req.SetBasicAuth(a.User, a.Password)
	} else if a.Bearer != "" {
		req.Header.Set("Authorization", "Bearer "+a.Bearer)
	}
}

// Stream opens an authenticated SSE response. The caller owns the response body.
func (a Auth) Stream(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, ErrUpstream
	}
	a.authorize(req)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUpstream
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		resp.Body.Close()
		return nil, ErrUpstream
	}
	return resp.Body, nil
}
