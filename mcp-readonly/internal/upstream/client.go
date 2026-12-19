package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

const maxBody = 512 << 10

type GETOnly struct{ Next http.RoundTripper }

func (t GETOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		return nil, errors.New("upstream transport requires GET")
	}
	return t.Next.RoundTrip(r)
}

type Client struct{ http *http.Client }

func New(timeout time.Duration) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxConnsPerHost = 8
	transport.MaxIdleConnsPerHost = 8
	return &Client{http: &http.Client{
		Transport: GETOnly{Next: transport},
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

type Failure struct{ Code string }

func (f *Failure) Error() string { return f.Code }

func (c *Client) Get(ctx context.Context, url string, out any) (int, error) {
	status, code, retry := c.get(ctx, url, out)
	if retry && ctx.Err() == nil {
		timer := time.NewTimer(100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			status, code, _ = c.get(ctx, url, out)
		case <-ctx.Done():
			code = "upstream_timeout"
		}
	}
	if code != "" {
		return status, &Failure{Code: code}
	}
	return status, nil
}

func (c *Client) get(ctx context.Context, url string, out any) (int, string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "upstream_request", false
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return requestFailure(0, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
			http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return res.StatusCode, "upstream_http", res.Header.Get("Retry-After") == ""
		default:
			return res.StatusCode, "upstream_http", false
		}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return requestFailure(res.StatusCode, err)
	}
	// All supported endpoints return a JSON object.
	if len(raw) > maxBody {
		return res.StatusCode, "upstream_invalid_response", false
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, out) != nil {
		return res.StatusCode, "upstream_invalid_response", false
	}
	return res.StatusCode, "", false
}

func requestFailure(status int, err error) (int, string, bool) {
	var networkError net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkError) && networkError.Timeout() {
		return status, "upstream_timeout", true
	}
	if errors.Is(err, context.Canceled) {
		return status, "request_canceled", false
	}
	return status, "upstream_connection", true
}
