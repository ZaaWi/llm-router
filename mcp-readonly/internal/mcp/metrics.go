package mcp

import (
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/zaawi/llm-router/mcp-readonly/internal/tools"
)

var bounds = [...]float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 10}

type toolMetrics struct {
	mu                                     sync.Mutex
	calls, errors, redactions, truncations uint64
	buckets                                [len(bounds)]uint64
	sum                                    float64
}

type metrics struct {
	tools map[string]*toolMetrics
	names []string
}

func newMetrics(definitions []tools.Definition) *metrics {
	m := &metrics{tools: map[string]*toolMetrics{"unknown": {}}, names: []string{"unknown"}}
	for _, t := range definitions {
		m.tools[t.Name] = &toolMetrics{}
		m.names = append(m.names, t.Name)
	}
	sort.Strings(m.names)
	return m
}

func (m *metrics) observe(name string, elapsed time.Duration, failed bool, redactions int, truncated bool) {
	t := m.tools[name]
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	if failed {
		t.errors++
	}
	if truncated {
		t.truncations++
	}
	t.redactions += uint64(redactions)
	seconds := elapsed.Seconds()
	t.sum += seconds
	for i, bound := range bounds {
		if seconds <= bound {
			t.buckets[i]++
		}
	}
}

func (m *metrics) serve(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	const prefix = "mcp_readonly_tool_"
	counters := []struct {
		name  string
		value func(*toolMetrics) uint64
	}{
		{"calls_total", func(t *toolMetrics) uint64 { return t.calls }},
		{"errors_total", func(t *toolMetrics) uint64 { return t.errors }},
		{"redactions_total", func(t *toolMetrics) uint64 { return t.redactions }},
		{"truncations_total", func(t *toolMetrics) uint64 { return t.truncations }},
	}
	// Copy the values before writing to a potentially slow scraper.
	snapshot := make(map[string]*toolMetrics, len(m.tools))
	for _, name := range m.names {
		t := m.tools[name]
		t.mu.Lock()
		snapshot[name] = &toolMetrics{calls: t.calls, errors: t.errors, redactions: t.redactions,
			truncations: t.truncations, buckets: t.buckets, sum: t.sum}
		t.mu.Unlock()
	}
	for _, c := range counters {
		fmt.Fprintf(w, "# TYPE %s%s counter\n", prefix, c.name)
		for _, name := range m.names {
			fmt.Fprintf(w, "%s%s{tool=%q} %d\n", prefix, c.name, name, c.value(snapshot[name]))
		}
	}
	const histogram = prefix + "duration_seconds"
	fmt.Fprintf(w, "# TYPE %s histogram\n", histogram)
	for _, name := range m.names {
		t := snapshot[name]
		for i, bound := range bounds {
			fmt.Fprintf(w, "%s_bucket{tool=%q,le=\"%g\"} %d\n", histogram, name, bound, t.buckets[i])
		}
		fmt.Fprintf(w, "%s_bucket{tool=%q,le=\"+Inf\"} %d\n", histogram, name, t.calls)
		fmt.Fprintf(w, "%s_sum{tool=%q} %g\n%s_count{tool=%q} %d\n", histogram, name, t.sum, histogram, name, t.calls)
	}
}
