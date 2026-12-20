package providers

import (
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeminiMissingKey(t *testing.T) {
	if Env["gemini"] != "GEMINI_API_KEY" {
		t.Fatal("Gemini environment mapping differs from LiteLLM")
	}
	for _, c := range []Client{{}, {Keys: map[string][]byte{"GEMINI_API_KEY": {}}}} {
		if status, err := c.Status(t.Context(), "gemini", true); err == nil || status.Configured || status.Health != "missing" {
			t.Fatalf("unexpected status: %+v", status)
		}
		if _, err := c.Models(t.Context(), "gemini", ""); err == nil || err.Error() != "provider key missing" {
			t.Fatal("Gemini model listing must require a configured key")
		}
	}
}

func TestGeminiNativeDiscovery(t *testing.T) {
	const key = "test-google-key"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1beta/models" || r.URL.Query().Get("pageSize") != "1000" {
			t.Error("unexpected Gemini discovery request")
		}
		if r.Header.Get("x-goog-api-key") != key || r.Header.Get("Authorization") != "" {
			t.Error("expected Gemini header authentication")
		}
		w.Write([]byte(`{"models":[
			{"name":"models/gemini-4-hydrogen","displayName":"Gemini 4 Hydrogen","inputTokenLimit":1048576,"supportedGenerationMethods":["countTokens","generateContent"]},
			{"name":"models/gemini-embedding","inputTokenLimit":2048,"supportedGenerationMethods":["embedContent"]}
		]}`))
	}))
	defer srv.Close()

	var list []Item
	path := strings.TrimPrefix(gemini, "https://generativelanguage.googleapis.com")
	err := discoverGemini(t.Context(), srv.URL+path, key, func(id string, size int, free bool) {
		list = append(list, Item{ID: id, Context: size, Free: free, Runnable: true})
	})
	want := Item{ID: "gemini-4-hydrogen", Context: 1048576, Runnable: true}
	if err != nil || len(list) != 1 || list[0] != want {
		t.Fatalf("unexpected Gemini catalog: %+v, err=%v", list, err)
	}
}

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
	if e != nil || len(list) != 2 || list[0].Context != 2048 || list[1].ID != "new-free" || !list[0].Runnable || !list[1].Runnable {
		t.Fatal("incorrect discovery")
	}
}

func TestOpenCodeProviderValidation(t *testing.T) {
	zen := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[
			{"id":"big-pickle","limit":{"context":200000},"cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
			{"id":"mimo-v2.6-flash-free","limit":{"context":200000},"cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
			{"id":"qwen4-max-free","status":"deprecated","limit":{"context":1000000},"cost":{"text":{"input":{"price":0},"output":{"price":0}}}}
		]}`))
	}))
	defer zen.Close()

	oc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/model":
			w.Write([]byte(`{"data":[]}`))
		case "/provider":
			w.Write([]byte(`{"connected":["opencode","gateway"],"all":[{"id":"opencode","models":{
				"big-pickle":{"id":"big-pickle","status":"active","limit":{"context":200000}},
				"deepseek-v4.1-flash-free":{"id":"deepseek-v4.1-flash-free","status":"active","limit":{"context":200000}},
				"qwen4-max-free":{"id":"qwen4-max-free","status":"deprecated","limit":{"context":1000000}}
			}}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer oc.Close()

	c := Client{Agent: opencode.Client{Base: oc.URL}, ZenCatalogURL: zen.URL}
	served, err := c.Models(t.Context(), "opencode", "free")
	if err != nil || len(served) != 2 {
		t.Fatalf("expected 2 active served models, got %+v err=%v", served, err)
	}
	for _, m := range served {
		if m.ID == "qwen4-max-free" || !m.Runnable {
			t.Fatalf("unexpected model in active served list: %+v", m)
		}
	}

	browsed, err := c.Browse(t.Context(), "opencode", "free")
	if err != nil || len(browsed) != 3 {
		t.Fatalf("expected 3 browsed models, got %+v err=%v", browsed, err)
	}
	runnable := map[string]bool{}
	for _, m := range browsed {
		if m.ID == "qwen4-max-free" {
			t.Fatal("deprecated qwen4-max-free must not appear in Browse")
		}
		runnable[m.ID] = m.Runnable
	}
	if !runnable["big-pickle"] || !runnable["deepseek-v4.1-flash-free"] || runnable["mimo-v2.6-flash-free"] {
		t.Fatalf("unexpected runnable flags: %+v", runnable)
	}

	for _, tc := range []struct {
		model       string
		wantServed  bool
		wantAllowed bool
	}{
		{"big-pickle", true, true},
		{"deepseek-v4.1-flash-free", true, true},
		{"mimo-v2.6-flash-free", false, true},
		{"qwen4-max-free", false, false},
		{"nonexistent-free", false, false},
	} {
		gotServed, err := c.OpenCodeServed(t.Context(), tc.model)
		if err != nil || gotServed != tc.wantServed {
			t.Fatalf("OpenCodeServed(%s) = %v, %v; want %v", tc.model, gotServed, err, tc.wantServed)
		}
		gotAllowed, err := c.OpenCodeAllowed(t.Context(), tc.model)
		if err != nil || gotAllowed != tc.wantAllowed {
			t.Fatalf("OpenCodeAllowed(%s) = %v, %v; want %v", tc.model, gotAllowed, err, tc.wantAllowed)
		}
	}

	// Disconnected opencode provider must report zero runnable models.
	disconnected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/model":
			w.Write([]byte(`{"data":[]}`))
		case "/provider":
			w.Write([]byte(`{"connected":["gateway"],"all":[{"id":"opencode","models":{"big-pickle":{"id":"big-pickle","status":"active"}}}]}`))
		}
	}))
	defer disconnected.Close()
	c2 := Client{Agent: opencode.Client{Base: disconnected.URL}}
	if list, err := c2.Models(t.Context(), "opencode", "free"); err != nil || len(list) != 0 {
		t.Fatalf("disconnected opencode returned models: %+v err=%v", list, err)
	}
}
