package notify

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sample() Event {
	return Event{
		Type:      Restarted,
		Kind:      "Deployment",
		Namespace: "production",
		Workload:  "myapp",
		Container: "app",
		Image:     "myorg/myapp:stable",
		From:      "sha256:0123456789abcdef0123",
		To:        "sha256:fedcba9876543210fedc",
		Detail:    "",
		DryRun:    false,
		Time:      time.Time{},
	}
}

// capture is an HTTP server that records every body it receives.
type capture struct {
	*httptest.Server

	mu     sync.Mutex
	paths  []string
	bodies []string
}

func newCapture(t *testing.T, status int) *capture {
	t.Helper()

	got := &capture{Server: nil, mu: sync.Mutex{}, paths: nil, bodies: nil}
	got.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		got.mu.Lock()
		got.paths = append(got.paths, r.URL.Path)
		got.bodies = append(got.bodies, string(body))
		got.mu.Unlock()

		w.WriteHeader(status)
	}))

	t.Cleanup(got.Close)

	return got
}

func (c *capture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.bodies)
}

func discard() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func TestText(t *testing.T) {
	t.Parallel()

	text := sample().Text()
	assert.Contains(t, text, "Deployment production/myapp (container app)")
	assert.Contains(t, text, "0123456789ab → fedcba987654")

	event := sample()
	event.Type, event.From, event.To = TagUpdated, "1.2.0", "1.3.0"
	assert.Contains(t, event.Text(), "1.2.0 → 1.3.0")

	event = sample()
	event.Type, event.Detail, event.DryRun = RolloutFailed, "timed out", true
	assert.True(t, strings.HasPrefix(event.Text(), "[dry run] "))
	assert.Contains(t, event.Text(), "timed out")
}

func TestSlackWebhookAndTelegram(t *testing.T) {
	t.Parallel()

	slackServer := newCapture(t, http.StatusOK)
	hookServer := newCapture(t, http.StatusNoContent)
	telegramServer := newCapture(t, http.StatusOK)

	notifier, err := New(Config{Channels: []Channel{
		{Type: TypeSlack, URL: slackServer.URL + "/services/T/B/x", Token: "", ChatID: "", Events: nil},
		{Type: TypeWebhook, URL: hookServer.URL + "/hook", Token: "", ChatID: "", Events: nil},
		{Type: TypeTelegram, URL: "", Token: "123:abc", ChatID: "-100", Events: nil},
	}}, discard())
	require.NoError(t, err)

	// Point Telegram at the test server instead of api.telegram.org.
	for _, tgt := range notifier.targets {
		if tg, ok := tgt.sender.(*telegram); ok {
			tg.base = telegramServer.URL
		}
	}

	notifier.Notify(t.Context(), sample())
	notifier.Wait()

	require.Equal(t, 1, slackServer.count())
	assert.Equal(t, "/services/T/B/x", slackServer.paths[0])

	var slackBody map[string]string
	require.NoError(t, json.Unmarshal([]byte(slackServer.bodies[0]), &slackBody))
	assert.Contains(t, slackBody["text"], "myapp")

	require.Equal(t, 1, hookServer.count())

	var hookBody map[string]any
	require.NoError(t, json.Unmarshal([]byte(hookServer.bodies[0]), &hookBody))
	assert.Equal(t, "restarted", hookBody["type"])
	assert.Equal(t, "myapp", hookBody["workload"])
	assert.Contains(t, hookBody["message"], "Restarting")

	require.Equal(t, 1, telegramServer.count())
	assert.Equal(t, "/bot123:abc/sendMessage", telegramServer.paths[0])
	assert.Contains(t, telegramServer.bodies[0], `"chat_id":"-100"`)
}

func TestEventFilter(t *testing.T) {
	t.Parallel()

	server := newCapture(t, http.StatusOK)

	notifier, err := New(Config{Channels: []Channel{
		{Type: TypeWebhook, URL: server.URL, Token: "", ChatID: "", Events: []string{"rollout_failed"}},
	}}, discard())
	require.NoError(t, err)

	notifier.Notify(t.Context(), sample()) // restarted: filtered out

	failed := sample()
	failed.Type = RolloutFailed
	notifier.Notify(t.Context(), failed)
	notifier.Wait()

	require.Equal(t, 1, server.count())
	assert.Contains(t, server.bodies[0], `"rollout_failed"`)
}

func TestFailingChannelDoesNotAffectOthers(t *testing.T) {
	t.Parallel()

	broken := newCapture(t, http.StatusInternalServerError)
	healthy := newCapture(t, http.StatusOK)

	notifier, err := New(Config{Channels: []Channel{
		{Type: TypeWebhook, URL: broken.URL, Token: "", ChatID: "", Events: nil},
		{Type: TypeWebhook, URL: healthy.URL, Token: "", ChatID: "", Events: nil},
	}}, discard())
	require.NoError(t, err)

	notifier.Notify(t.Context(), sample())
	notifier.Wait()

	assert.Equal(t, 1, broken.count())
	assert.Equal(t, 1, healthy.count())
}

func TestEnvExpansionAndRedaction(t *testing.T) {
	t.Setenv("DEITIES_TEST_SLACK", "http://127.0.0.1:1/secret-token")

	notifier, err := New(Config{Channels: []Channel{
		{Type: TypeSlack, URL: "${DEITIES_TEST_SLACK}", Token: "", ChatID: "", Events: nil},
	}}, discard())
	require.NoError(t, err)

	sender, ok := notifier.targets[0].sender.(*slack)
	require.True(t, ok)
	assert.Equal(t, "http://127.0.0.1:1/secret-token", sender.url)

	// Port 1 refuses connections; the error must not leak the URL (the URL is
	// the Slack credential).
	err = sender.Send(t.Context(), sample())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret-token")
}

func TestDisabledNotifierIsANoop(t *testing.T) {
	t.Parallel()

	notifier, err := New(Config{Channels: nil}, discard())
	require.NoError(t, err)
	assert.False(t, notifier.Enabled())

	notifier.Notify(t.Context(), sample())
	notifier.Wait()

	var nilNotifier *Notifier

	assert.False(t, nilNotifier.Enabled())
	nilNotifier.Notify(t.Context(), sample())
	nilNotifier.Wait()
}
