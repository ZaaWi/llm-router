package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

type Auth struct{ Bearer, User, Password string }

// Never propagate provider bodies, URLs, or header parsing errors.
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
	if a.User != "" {
		req.SetBasicAuth(a.User, a.Password)
	} else if a.Bearer != "" {
		req.Header.Set("Authorization", "Bearer "+a.Bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return HTTPError(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil || len(data) > 4<<20 || (out != nil && json.Unmarshal(data, out) != nil) {
		return ErrUpstream
	}
	return nil
}
