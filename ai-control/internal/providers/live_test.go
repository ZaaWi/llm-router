package providers

import (
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNativeDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			t.Error("missing runtime auth")
		}
		if r.URL.Path != "/api/model" {
			t.Error("unexpected path")
		}
		w.Write([]byte(`{"data":[{"providerID":"other","id":"not-native-free"},{"providerID":"opencode","id":"big-pickle","limit":{"context":2048}},{"providerID":"opencode","id":"new-free"},{"providerID":"opencode","id":"paid"}]}`))
	}))
	defer srv.Close()
	c := Client{Agent: opencode.Client{Base: srv.URL, Auth: transport.Auth{User: "test"}}}
	list, e := c.Models(t.Context(), "opencode", "free")
	if e != nil || len(list) != 2 || list[0].Context != 2048 || list[1].ID != "new-free" {
		t.Fatal("incorrect discovery")
	}
}
