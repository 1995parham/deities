// Package metrics exposes Deities' counters in the Prometheus text format.
//
// It is a deliberately tiny implementation (counters, gauges and one histogram
// type, with labels) so that the controller does not need a new dependency to
// be observable. The output is the standard exposition format, so it can be
// swapped for prometheus/client_golang later without touching the scrape side.
package metrics

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const separator = "\xff"

type family interface {
	write(w io.Writer)
	name() string
}

// Registry holds metric families and serves them.
type Registry struct {
	mu       sync.Mutex
	families []family
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{mu: sync.Mutex{}, families: nil}
}

func (r *Registry) add(f family) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.families = append(r.families, f)
}

// Handler serves the registry in the Prometheus text exposition format.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

		r.mu.Lock()
		families := slices.Clone(r.families)
		r.mu.Unlock()

		sort.Slice(families, func(i, j int) bool { return families[i].name() < families[j].name() })

		for _, f := range families {
			f.write(w)
		}
	})
}

type vec struct {
	mu     sync.Mutex
	fqName string
	help   string
	kind   string
	labels []string
}

func (v *vec) name() string { return v.fqName }

func (v *vec) header(w io.Writer) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", v.fqName, escapeHelp(v.help), v.fqName, v.kind)
}

func (v *vec) key(values []string) string {
	if len(values) != len(v.labels) {
		panic(fmt.Sprintf("metrics: %s expects %d label values, got %d", v.fqName, len(v.labels), len(values)))
	}

	return strings.Join(values, separator)
}

func (v *vec) render(key string, extra ...string) string {
	if len(v.labels) == 0 && len(extra) == 0 {
		return ""
	}

	var values []string
	if len(v.labels) > 0 {
		values = strings.Split(key, separator)
	}

	pairs := make([]string, 0, len(v.labels)+len(extra)/2)
	for i, label := range v.labels {
		pairs = append(pairs, fmt.Sprintf(`%s="%s"`, label, escapeLabel(values[i])))
	}

	for i := 0; i+1 < len(extra); i += 2 {
		pairs = append(pairs, fmt.Sprintf(`%s="%s"`, extra[i], escapeLabel(extra[i+1])))
	}

	return "{" + strings.Join(pairs, ",") + "}"
}

func escapeLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)

	return strings.ReplaceAll(value, "\n", `\n`)
}

func escapeHelp(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, `\`, `\\`), "\n", `\n`)
}

func format(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// Counter is a monotonically increasing value, optionally split by labels.
type Counter struct {
	vec

	values map[string]float64
}

// NewCounter registers a counter.
func (r *Registry) NewCounter(name, help string, labels ...string) *Counter {
	counter := &Counter{
		vec:    vec{mu: sync.Mutex{}, fqName: name, help: help, kind: "counter", labels: labels},
		values: map[string]float64{},
	}
	r.add(counter)

	return counter
}

// Inc adds one.
func (c *Counter) Inc(labelValues ...string) { c.Add(1, labelValues...) }

// Add adds a non-negative amount.
func (c *Counter) Add(delta float64, labelValues ...string) {
	if delta < 0 {
		return
	}

	key := c.key(labelValues)

	c.mu.Lock()
	c.values[key] += delta
	c.mu.Unlock()
}

// Value returns the current value; it exists for tests.
func (c *Counter) Value(labelValues ...string) float64 {
	key := c.key(labelValues)

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.values[key]
}

func (c *Counter) write(w io.Writer) {
	c.header(w)

	c.mu.Lock()
	defer c.mu.Unlock()

	for _, key := range sortedKeys(c.values) {
		_, _ = fmt.Fprintf(w, "%s%s %s\n", c.fqName, c.render(key), format(c.values[key]))
	}
}

// Gauge is a value that can go up and down.
type Gauge struct {
	vec

	values map[string]float64
}

// NewGauge registers a gauge.
func (r *Registry) NewGauge(name, help string, labels ...string) *Gauge {
	gauge := &Gauge{
		vec:    vec{mu: sync.Mutex{}, fqName: name, help: help, kind: "gauge", labels: labels},
		values: map[string]float64{},
	}
	r.add(gauge)

	return gauge
}

// Set sets the value.
func (g *Gauge) Set(value float64, labelValues ...string) {
	key := g.key(labelValues)

	g.mu.Lock()
	g.values[key] = value
	g.mu.Unlock()
}

// Value returns the current value; it exists for tests.
func (g *Gauge) Value(labelValues ...string) float64 {
	key := g.key(labelValues)

	g.mu.Lock()
	defer g.mu.Unlock()

	return g.values[key]
}

func (g *Gauge) write(w io.Writer) {
	g.header(w)

	g.mu.Lock()
	defer g.mu.Unlock()

	for _, key := range sortedKeys(g.values) {
		_, _ = fmt.Fprintf(w, "%s%s %s\n", g.fqName, g.render(key), format(g.values[key]))
	}
}

// Histogram counts observations into cumulative buckets.
type Histogram struct {
	vec

	bounds []float64
	series map[string]*histogramSeries
}

type histogramSeries struct {
	buckets []uint64 // one per bound, non-cumulative; +Inf is count
	count   uint64
	sum     float64
}

// NewHistogram registers a histogram with the given upper bounds, which must
// be ascending.
func (r *Registry) NewHistogram(name, help string, bounds []float64, labels ...string) *Histogram {
	histogram := &Histogram{
		vec:    vec{mu: sync.Mutex{}, fqName: name, help: help, kind: "histogram", labels: labels},
		bounds: slices.Clone(bounds),
		series: map[string]*histogramSeries{},
	}
	r.add(histogram)

	return histogram
}

// Observe records one observation.
func (h *Histogram) Observe(value float64, labelValues ...string) {
	key := h.key(labelValues)

	h.mu.Lock()
	defer h.mu.Unlock()

	series, ok := h.series[key]
	if !ok {
		series = &histogramSeries{buckets: make([]uint64, len(h.bounds)), count: 0, sum: 0}
		h.series[key] = series
	}

	series.count++
	series.sum += value

	for i, bound := range h.bounds {
		if value <= bound {
			series.buckets[i]++

			break
		}
	}
}

func (h *Histogram) write(w io.Writer) {
	h.header(w)

	h.mu.Lock()
	defer h.mu.Unlock()

	for _, key := range sortedKeys(h.series) {
		series := h.series[key]

		var cumulative uint64

		for i, bound := range h.bounds {
			cumulative += series.buckets[i]
			_, _ = fmt.Fprintf(w, "%s_bucket%s %d\n", h.fqName, h.render(key, "le", format(bound)), cumulative)
		}

		_, _ = fmt.Fprintf(w, "%s_bucket%s %d\n", h.fqName, h.render(key, "le", "+Inf"), series.count)
		_, _ = fmt.Fprintf(w, "%s_sum%s %s\n", h.fqName, h.render(key), format(series.sum))
		_, _ = fmt.Fprintf(w, "%s_count%s %d\n", h.fqName, h.render(key), series.count)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}

// Metrics is the set of metrics Deities exports.
type Metrics struct {
	Registry *Registry

	// Checks counts completed check cycles, by result ("ok" or "error").
	Checks *Counter
	// CheckDuration observes how long a check cycle took.
	CheckDuration *Histogram
	// LastCheck is the Unix time the last check cycle finished.
	LastCheck *Gauge
	// Watched is the number of containers currently watched.
	Watched *Gauge
	// RegistryErrors counts failed registry requests, by registry.
	RegistryErrors *Counter
	// Restarts counts restarts triggered by a digest change.
	Restarts *Counter
	// TagUpdates counts image tag changes made by semver tracking.
	TagUpdates *Counter
	// Rollouts counts rollouts that Deities watched, by result.
	Rollouts *Counter
	// Rollbacks counts reverted tag updates.
	Rollbacks *Counter
	// Webhooks counts webhook requests, by result.
	Webhooks *Counter
}

// New creates the metrics and registers them.
func New() *Metrics {
	registry := NewRegistry()

	return &Metrics{
		Registry: registry,
		Checks: registry.NewCounter(
			"deities_checks_total", "Completed check cycles.", "result"),
		CheckDuration: registry.NewHistogram(
			"deities_check_duration_seconds", "Duration of check cycles.",
			[]float64{0.1, 0.5, 1, 2.5, 5, 10, 30, 60}),
		LastCheck: registry.NewGauge(
			"deities_last_check_timestamp_seconds", "Unix time the last check cycle finished."),
		Watched: registry.NewGauge(
			"deities_watched_containers", "Containers currently watched."),
		RegistryErrors: registry.NewCounter(
			"deities_registry_errors_total", "Failed registry requests.", "registry"),
		Restarts: registry.NewCounter(
			"deities_restarts_total", "Restarts triggered by a new image digest.", "kind", "namespace", "workload"),
		TagUpdates: registry.NewCounter(
			"deities_tag_updates_total", "Image tag updates made by semver tracking.", "kind", "namespace", "workload"),
		Rollouts: registry.NewCounter(
			"deities_rollouts_total", "Rollouts started by Deities, by result.", "result"),
		Rollbacks: registry.NewCounter(
			"deities_rollbacks_total", "Tag updates reverted after a failed rollout.", "kind", "namespace", "workload"),
		Webhooks: registry.NewCounter(
			"deities_webhook_requests_total", "Webhook requests received, by result.", "result"),
	}
}
