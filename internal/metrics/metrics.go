// Package metrics keeps a tiny dependency-free set of Prometheus counters.
package metrics

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

// Metrics is the process-wide counter set.
type Metrics struct {
	started          time.Time
	RunsStarted      atomic.Int64
	RunsSucceeded    atomic.Int64
	RunsFailed       atomic.Int64
	ModelCalls       atomic.Int64
	ModelCostMicros  atomic.Int64
	ToolCalls        atomic.Int64
	ToolDenied       atomic.Int64
	WebhooksReceived atomic.Int64
	WebhooksRejected atomic.Int64
	AgentInvocations atomic.Int64
}

// New creates a Metrics set.
func New() *Metrics { return &Metrics{started: time.Now()} }

// AddCost records model spend in USD.
func (m *Metrics) AddCost(usd float64) { m.ModelCostMicros.Add(int64(usd * 1e6)) }

// Handler serves the counters in Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		counters := []struct {
			name string
			help string
			v    int64
		}{
			{"aegisforge_runs_started_total", "Workflow runs that entered the running state", m.RunsStarted.Load()},
			{"aegisforge_runs_succeeded_total", "Workflow runs that opened a pull request", m.RunsSucceeded.Load()},
			{"aegisforge_runs_failed_total", "Workflow runs that ended in failure", m.RunsFailed.Load()},
			{"aegisforge_model_calls_total", "Model completions executed by the gateway", m.ModelCalls.Load()},
			{"aegisforge_model_cost_micros_total", "Model spend in micro-dollars", m.ModelCostMicros.Load()},
			{"aegisforge_tool_calls_total", "Agent tool calls executed", m.ToolCalls.Load()},
			{"aegisforge_tool_denied_total", "Agent tool calls denied by policy", m.ToolDenied.Load()},
			{"aegisforge_webhooks_received_total", "GitHub webhook deliveries received", m.WebhooksReceived.Load()},
			{"aegisforge_webhooks_rejected_total", "GitHub webhook deliveries rejected", m.WebhooksRejected.Load()},
			{"aegisforge_agent_invocations_total", "Agent role invocations sent to the Python runtime", m.AgentInvocations.Load()},
			{"aegisforge_uptime_seconds", "Process uptime in seconds", int64(time.Since(m.started).Seconds())},
		}
		for _, c := range counters {
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", c.name, c.help, c.name, c.name, c.v)
		}
	})
}
