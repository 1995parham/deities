package server_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/1995parham/deities/internal/metrics"
	"github.com/1995parham/deities/internal/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeController struct {
	mu        sync.Mutex
	ready     bool
	accept    bool
	triggered []string
}

func (f *fakeController) Trigger(repository string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.triggered = append(f.triggered, repository)

	return f.accept
}

func (f *fakeController) Ready() bool { return f.ready }

func newServer(t *testing.T, token string) (*server.Server, *fakeController, *metrics.Metrics) {
	t.Helper()

	ctrl := &fakeController{mu: sync.Mutex{}, ready: false, accept: true, triggered: nil}
	m := metrics.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	return server.New(server.Config{Address: "127.0.0.1:0", WebhookToken: token}, ctrl, m, logger), ctrl, m
}

func do(handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	return recorder
}

func TestProbes(t *testing.T) {
	t.Parallel()

	srv, ctrl, _ := newServer(t, "")

	assert.Equal(t, http.StatusOK, do(srv.Handler(), http.MethodGet, "/healthz", "", nil).Code)
	assert.Equal(t, http.StatusServiceUnavailable, do(srv.Handler(), http.MethodGet, "/readyz", "", nil).Code)

	ctrl.ready = true

	assert.Equal(t, http.StatusOK, do(srv.Handler(), http.MethodGet, "/readyz", "", nil).Code)
}

func TestMetricsEndpoint(t *testing.T) {
	t.Parallel()

	srv, _, m := newServer(t, "")
	m.Watched.Set(7)

	recorder := do(srv.Handler(), http.MethodGet, "/metrics", "", nil)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "deities_watched_containers 7")
}

func TestWebhookIsOffWithoutAToken(t *testing.T) {
	t.Parallel()

	srv, ctrl, _ := newServer(t, "")

	assert.False(t, srv.WebhookEnabled())
	assert.Equal(t, http.StatusNotFound, do(srv.Handler(), http.MethodPost, "/webhook", "{}", nil).Code)
	assert.Empty(t, ctrl.triggered)
}

func TestWebhookAuth(t *testing.T) {
	t.Parallel()

	srv, ctrl, m := newServer(t, "s3cret")
	body := `{"repository":{"repo_name":"myorg/myapp"},"push_data":{"tag":"stable"}}`

	for name, req := range map[string]*httptest.ResponseRecorder{
		"no token":    do(srv.Handler(), http.MethodPost, "/webhook", body, nil),
		"wrong token": do(srv.Handler(), http.MethodPost, "/webhook?token=nope", body, nil),
		"wrong bearer": do(srv.Handler(), http.MethodPost, "/webhook", body,
			map[string]string{"Authorization": "Bearer nope"}),
	} {
		assert.Equal(t, http.StatusUnauthorized, req.Code, name)
	}

	assert.Empty(t, ctrl.triggered, "unauthenticated requests never reach the controller")
	assert.InDelta(t, 3, m.Webhooks.Value("unauthorized"), 0)

	for name, recorder := range map[string]*httptest.ResponseRecorder{
		"query":  do(srv.Handler(), http.MethodPost, "/webhook?token=s3cret", body, nil),
		"bearer": do(srv.Handler(), http.MethodPost, "/webhook", body, map[string]string{"Authorization": "Bearer s3cret"}),
		"header": do(srv.Handler(), http.MethodPost, "/webhook", body, map[string]string{"X-Deities-Token": "s3cret"}),
	} {
		assert.Equal(t, http.StatusAccepted, recorder.Code, name)
		assert.Contains(t, recorder.Body.String(), "myorg/myapp", name)
	}

	assert.Equal(t, []string{"myorg/myapp", "myorg/myapp", "myorg/myapp"}, ctrl.triggered)
}

func TestWebhookRejectsBadBodiesAndMethods(t *testing.T) {
	t.Parallel()

	srv, ctrl, _ := newServer(t, "s3cret")
	auth := map[string]string{"X-Deities-Token": "s3cret"}

	assert.Equal(t, http.StatusBadRequest, do(srv.Handler(), http.MethodPost, "/webhook", "{nope", auth).Code)
	assert.Equal(t, http.StatusBadRequest,
		do(srv.Handler(), http.MethodPost, "/webhook", `{"image":"a b"}`, auth).Code)
	assert.Equal(t, http.StatusMethodNotAllowed, do(srv.Handler(), http.MethodGet, "/webhook", "", auth).Code)
	assert.Empty(t, ctrl.triggered)
}

func TestWebhookReportsCoalescing(t *testing.T) {
	t.Parallel()

	srv, ctrl, m := newServer(t, "s3cret")
	ctrl.accept = false

	recorder := do(srv.Handler(), http.MethodPost, "/webhook", `{"repository":"myorg/myapp"}`,
		map[string]string{"X-Deities-Token": "s3cret"})

	assert.Equal(t, http.StatusAccepted, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "coalesced")
	assert.InDelta(t, 1, m.Webhooks.Value("coalesced"), 0)
}

func TestParsePayload(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		body string
		want server.PushEvent
	}{
		"docker hub": {
			`{"push_data":{"tag":"latest"},"repository":{"repo_name":"myorg/myapp","name":"myapp"}}`,
			server.PushEvent{Repository: "myorg/myapp", Tag: "latest"},
		},
		"harbor": {
			`{"type":"PUSH_ARTIFACT","event_data":{"resources":[{"tag":"v1"}],"repository":{"repo_full_name":"lib/app"}}}`,
			server.PushEvent{Repository: "lib/app", Tag: "v1"},
		},
		"github packages": {
			`{"action":"published","package":{"name":"app","namespace":"Me","package_version":` +
				`{"container_metadata":{"tag":{"name":"v2"}}}}}`,
			server.PushEvent{Repository: "ghcr.io/me/app", Tag: "v2"},
		},
		"generic repository and tag": {
			`{"repository":"myorg/myapp","tag":"stable"}`,
			server.PushEvent{Repository: "myorg/myapp", Tag: "stable"},
		},
		"generic image": {
			`{"image":"ghcr.io/me/app:v3"}`,
			server.PushEvent{Repository: "ghcr.io/me/app", Tag: "v3"},
		},
		"unknown but valid": {`{"hello":"world"}`, server.PushEvent{Repository: "", Tag: ""}},
		"empty body":        {``, server.PushEvent{Repository: "", Tag: ""}},
	}

	for name, tc := range cases {
		got, err := server.ParsePayload([]byte(tc.body))
		require.NoError(t, err, name)
		assert.Equal(t, tc.want, got, name)
	}

	_, err := server.ParsePayload([]byte("[1,2"))
	require.Error(t, err)
}

func TestStartAndShutdown(t *testing.T) {
	t.Parallel()

	srv, _, _ := newServer(t, "")
	require.NoError(t, srv.Start())

	resp, err := http.Get("http://" + srv.Addr() + "/healthz") //nolint:noctx // test against a loopback server.
	require.NoError(t, err)

	_ = resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, srv.Shutdown(context.Background()))
}
