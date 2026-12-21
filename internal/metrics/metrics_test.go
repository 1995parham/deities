package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/1995parham/deities/internal/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func scrape(t *testing.T, registry *metrics.Registry) string {
	t.Helper()

	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Content-Type"), "text/plain")

	return recorder.Body.String()
}

func TestExposition(t *testing.T) {
	t.Parallel()

	registry := metrics.NewRegistry()
	counter := registry.NewCounter("things_total", "Things done.", "kind", "who")
	gauge := registry.NewGauge("level", "Current level.")

	counter.Inc("a", "x")
	counter.Add(2, "a", "x")
	counter.Inc("b", `quote"back\slash`)
	counter.Add(-5, "a", "x") // ignored: counters never go down
	gauge.Set(3.5)

	assert.InDelta(t, 3, counter.Value("a", "x"), 0)
	assert.InDelta(t, 3.5, gauge.Value(), 0)

	body := scrape(t, registry)

	assert.Contains(t, body, "# HELP things_total Things done.\n# TYPE things_total counter\n")
	assert.Contains(t, body, `things_total{kind="a",who="x"} 3`+"\n")
	assert.Contains(t, body, `things_total{kind="b",who="quote\"back\\slash"} 1`+"\n")
	assert.Contains(t, body, "# TYPE level gauge\nlevel 3.5\n")
	assert.Less(t, strings.Index(body, "level"), strings.Index(body, "things_total"), "families are sorted by name")
}

func TestHistogram(t *testing.T) {
	t.Parallel()

	registry := metrics.NewRegistry()
	histogram := registry.NewHistogram("took_seconds", "How long.", []float64{1, 5})

	histogram.Observe(0.5)
	histogram.Observe(1)
	histogram.Observe(3)
	histogram.Observe(100)

	body := scrape(t, registry)

	assert.Contains(t, body, `took_seconds_bucket{le="1"} 2`+"\n")
	assert.Contains(t, body, `took_seconds_bucket{le="5"} 3`+"\n", "buckets are cumulative")
	assert.Contains(t, body, `took_seconds_bucket{le="+Inf"} 4`+"\n")
	assert.Contains(t, body, "took_seconds_sum 104.5\n")
	assert.Contains(t, body, "took_seconds_count 4\n")
}

func TestWrongLabelCountPanics(t *testing.T) {
	t.Parallel()

	counter := metrics.NewRegistry().NewCounter("c_total", "c", "one")

	assert.Panics(t, func() { counter.Inc() })
	assert.Panics(t, func() { counter.Inc("a", "b") })
}

func TestDefaultMetricsRegister(t *testing.T) {
	t.Parallel()

	all := metrics.New()
	all.Checks.Inc("ok")
	all.Restarts.Inc("Deployment", "default", "web")
	all.Watched.Set(4)

	body := scrape(t, all.Registry)

	for _, want := range []string{
		`deities_checks_total{result="ok"} 1`,
		`deities_restarts_total{kind="Deployment",namespace="default",workload="web"} 1`,
		"deities_watched_containers 4",
		"# TYPE deities_check_duration_seconds histogram",
	} {
		assert.Contains(t, body, want)
	}
}
