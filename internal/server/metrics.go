package server

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// metrics is what operators watch. A label has a few fixed values only, and never the name of a workspace, a repository or a person.
type metrics struct {
	registry  *prometheus.Registry
	panics    *prometheus.CounterVec
	passes    *prometheus.CounterVec
	passed    *prometheus.GaugeVec
	launches  *prometheus.CounterVec
	launching prometheus.Histogram
	waited    *prometheus.HistogramVec
	unclaimed prometheus.Counter
	builds    *prometheus.CounterVec
	requests  *prometheus.CounterVec
	latency   *prometheus.HistogramVec
}

func newMetrics() *metrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	m := &metrics{
		registry: prometheus.NewRegistry(),
		panics:   counter("labic_panics_total", "Panics in background work that the process survived.", "work"),
		passes:   counter("labic_passes_total", "Runs of the passes that look after builds, by their result.", "pass", "result"),
		passed: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "labic_pass_success_timestamp_seconds", Help: "When a pass ended without an error last, or began to be repeated.",
		}, []string{"pass"}),
		launches: counter("labic_build_launches_total", "Requests for a build machine at the launcher, by their result.", "result"),
		launching: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "labic_build_launch_seconds", Help: "Time until the launcher accepted a build machine.", Buckets: []float64{1, 2, 5, 10, 20, 30, 60, 120, 300},
		}),
		waited: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "labic_build_wait_seconds", Help: "Time from the start of a build to its machine.", Buckets: []float64{1, 5, 15, 60, 300, 900, 1800, 3600, 7200, 21600},
		}, []string{"os", "plan"}),
		unclaimed: prometheus.NewCounter(prometheus.CounterOpts{Name: "labic_build_machines_unclaimed_total", Help: "Build machines that never claimed their build."}),
		builds:    counter("labic_builds_ended_total", "Builds that ended, by their status.", "os", "status"),
		requests:  counter("labic_http_requests_total", "Requests on the public listener.", "part", "code"),
		latency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "labic_http_request_seconds", Help: "Time to answer a request on the public listener.", Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		}, []string{"part"}),
	}
	// Prometheus sees the first event only when the counter was there before it.
	for _, work := range []string{"background", "scheduler", "release", "store package", "outbox", "maintenance"} {
		m.panics.WithLabelValues(work)
	}
	for _, result := range []string{"started", "refused", "failed"} {
		m.launches.WithLabelValues(result)
	}
	m.registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.panics, m.passes, m.passed, m.launches, m.launching, m.waited, m.unclaimed, m.builds, m.requests, m.latency)
	return m
}

// expect makes the numbers of a pass visible before its first run. Its time starts now, so that a pass that never works is noticed as well.
func (m *metrics) expect(pass string, now time.Time) {
	m.passed.WithLabelValues(pass).Set(float64(now.UnixMilli()) / 1000)
	m.panics.WithLabelValues(pass)
	m.passes.WithLabelValues(pass, "ok")
	m.passes.WithLabelValues(pass, "failed")
}

func (m *metrics) ranPass(name string, failed bool, now time.Time) {
	result := "ok"
	if failed {
		result = "failed"
	} else {
		m.passed.WithLabelValues(name).Set(float64(now.UnixMilli()) / 1000)
	}
	m.passes.WithLabelValues(name, result).Inc()
}

// launched counts what became of a request for a machine that began at asked.
func (m *metrics) launched(build store.Build, paid bool, asked, now time.Time, err error) {
	switch {
	case err == nil:
		m.launches.WithLabelValues("started").Inc()
		m.launching.Observe(now.Sub(asked).Seconds())
		m.wait(build, paid, asked)
	case launcher.Refused(err):
		m.launches.WithLabelValues("refused").Inc()
	default:
		m.launches.WithLabelValues("failed").Inc()
	}
}

func (m *metrics) wait(build store.Build, paid bool, now time.Time) {
	plan := "free"
	if paid {
		plan = "paid"
	}
	m.waited.WithLabelValues(build.HostOS, plan).Observe(now.Sub(build.QueuedSince()).Seconds())
}

func (m *metrics) ended(build store.Build) {
	m.builds.WithLabelValues(build.HostOS, string(build.Status)).Inc()
}

// requestPart names the part of the service that a route belongs to.
func requestPart(pattern string) string {
	_, path, _ := strings.Cut(pattern, " ")
	for _, part := range []struct{ prefix, name string }{
		{"/static/", "static"}, {"/healthz", "health"}, {"/readyz", "health"}, {"/api/v1/github/", "webhook"}, {"/api/v1/stripe/", "webhook"},
		{"/api/v1/agent", "agent"}, {"/api/v1/build-hosts/", "host"}, {"/api/v1/builds/", "machine"}, {"/api/", "api"}, {"/", "page"},
	} {
		if strings.HasPrefix(path, part.prefix) {
			return part.name
		}
	}
	return "none"
}

// MetricsHandler serves the metrics. It belongs on a listener that the public cannot reach.
func (s *Server) MetricsHandler() http.Handler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(stateCollector{s})
	return promhttp.HandlerFor(prometheus.Gatherers{s.metrics.registry, registry}, promhttp.HandlerOpts{})
}

// stateCollector reads what the database knows when Prometheus asks, so the numbers are right after a restart and with changes of the command line tool.
type stateCollector struct{ s *Server }

// stateTime is how long the database may take to answer Prometheus.
const stateTime = 5 * time.Second

var (
	databaseUp     = prometheus.NewDesc("labic_database_up", "Whether the database answers.", nil, nil)
	openBuilds     = prometheus.NewDesc("labic_builds_open", "Builds that have not ended.", []string{"os", "status"}, nil)
	oldestQueued   = prometheus.NewDesc("labic_build_queue_oldest_seconds", "How long the oldest build has waited that only needs a machine of the platform, or 0 without one.", []string{"os"}, nil)
	launchesPaused = prometheus.NewDesc("labic_build_launches_stopped", "Whether an operator stopped all launches.", nil, nil)
	unneeded       = prometheus.NewDesc("labic_build_machines_unneeded", "Machines of the launcher that no build needs and that are not gone yet.", nil, nil)
	oldestUnneeded = prometheus.NewDesc("labic_build_machines_unneeded_oldest_seconds", "How long the oldest one has not been needed, or 0 without one.", nil, nil)
	budgetUsed     = prometheus.NewDesc("labic_build_budget_used_ratio", "Share of the budget for build machines that is used.", []string{"period"}, nil)
)

func (c stateCollector) Describe(descs chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{databaseUp, openBuilds, oldestQueued, launchesPaused, unneeded, oldestUnneeded, budgetUsed} {
		descs <- desc
	}
}

func (c stateCollector) Collect(out chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), stateTime)
	defer cancel()
	values, err := c.s.stateMetrics(ctx)
	up := 1.0
	if err != nil {
		slog.Warn("read the metrics from the database failed", "error", err)
		up, values = 0, nil
	}
	out <- prometheus.MustNewConstMetric(databaseUp, prometheus.GaugeValue, up)
	for _, value := range values {
		out <- value
	}
}

func (s *Server) stateMetrics(ctx context.Context) ([]prometheus.Metric, error) {
	if !s.cfg.Builds.Enabled {
		return nil, s.store.Ping(ctx)
	}
	open, err := s.store.OpenBuilds(ctx)
	if err != nil {
		return nil, err
	}
	pause, err := s.store.BuildPause(ctx)
	if err != nil {
		return nil, err
	}
	machines, err := s.store.UnneededBuildMachines(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	use, err := s.store.MachineUse(ctx, now)
	if err != nil {
		return nil, err
	}
	queued := map[int64]time.Time{}
	for _, build := range open {
		queued[build.ID] = build.QueuedSince()
	}
	var out []prometheus.Metric
	gauge := func(desc *prometheus.Desc, value float64, labels ...string) {
		out = append(out, prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, value, labels...))
	}
	for _, system := range []string{store.OSLinux, store.OSMacOS} {
		counts, oldest := map[store.BuildStatus]int{}, time.Duration(0)
		for _, build := range open {
			if build.HostOS == system {
				counts[build.Status]++
			}
		}
		queue, err := s.store.BuildQueue(ctx, system, store.PoolPlatform, 0)
		if err != nil {
			return nil, err
		}
		for _, workspace := range queue.Workspaces {
			// These wait for something that no operator can change.
			if workspace.SigningPaused || workspace.Running >= runningPlan(workspace.Workspace).Concurrency {
				continue
			}
			if at, ok := queued[workspace.Builds[0].ID]; ok {
				oldest = max(oldest, now.Sub(at))
			}
		}
		for _, status := range []store.BuildStatus{store.BuildAwaitingApproval, store.BuildQueued, store.BuildLaunching, store.BuildRunning} {
			gauge(openBuilds, float64(counts[status]), system, string(status))
		}
		gauge(oldestQueued, oldest.Seconds(), system)
	}
	stopped := 0.0
	if pause.Reason != "" {
		stopped = 1
	}
	gauge(launchesPaused, stopped)
	oldest := time.Duration(0)
	for _, machine := range machines {
		since := machine.CreatedAt
		if machine.BuildEndedAt != nil {
			since = *machine.BuildEndedAt
		}
		oldest = max(oldest, now.Sub(since))
	}
	gauge(unneeded, float64(len(machines)))
	gauge(oldestUnneeded, oldest.Seconds())
	budget := s.buildBudget()
	if budget.Day > 0 {
		gauge(budgetUsed, float64(use.Used.Day)/float64(budget.Day), "day")
	}
	if budget.Month > 0 {
		gauge(budgetUsed, float64(use.Used.Month)/float64(budget.Month), "month")
	}
	return out, nil
}
