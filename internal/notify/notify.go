// Package notify tells people what Deities did: it sends a message to Slack,
// Telegram or a generic webhook whenever a workload is restarted, updated,
// rolled back, or fails to roll out.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Channel types accepted in the configuration.
const (
	TypeSlack    = "slack"
	TypeTelegram = "telegram"
	TypeWebhook  = "webhook"
)

// EventType says what happened.
type EventType string

const (
	// Restarted: the workload was restarted because its image digest changed.
	Restarted EventType = "restarted"
	// TagUpdated: the workload's image was moved to a newer tag.
	TagUpdated EventType = "tag_updated"
	// RolloutSucceeded: a rollout started by Deities completed.
	RolloutSucceeded EventType = "rollout_succeeded"
	// RolloutFailed: a rollout started by Deities did not complete in time.
	RolloutFailed EventType = "rollout_failed"
	// RolledBack: a failed tag update was reverted to the previous image.
	RolledBack EventType = "rolled_back"
	// Failed: Deities could not act on the workload.
	Failed EventType = "failed"
)

// Event is one thing worth telling people about.
type Event struct {
	Type      EventType `json:"type"`
	Kind      string    `json:"kind"`
	Namespace string    `json:"namespace"`
	Workload  string    `json:"workload"`
	Container string    `json:"container"`
	Image     string    `json:"image"`
	// From and To are the old and new digest (Restarted) or tag (TagUpdated).
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Detail carries an error message or other context.
	Detail string `json:"detail,omitempty"`
	// DryRun is set when Deities only reports what it would have done.
	DryRun bool      `json:"dry_run"`
	Time   time.Time `json:"time"`
}

// Text renders the event as a short human-readable message.
func (e Event) Text() string {
	target := fmt.Sprintf("%s %s/%s (container %s)", e.Kind, e.Namespace, e.Workload, e.Container)

	var text string

	switch e.Type {
	case Restarted:
		text = fmt.Sprintf("Restarting %s: %s has a new digest, %s → %s", target, e.Image, short(e.From), short(e.To))
	case TagUpdated:
		text = fmt.Sprintf("Updating %s: %s → %s", target, e.From, e.To)
	case RolloutSucceeded:
		text = fmt.Sprintf("Rollout of %s completed", target)
	case RolloutFailed:
		text = fmt.Sprintf("Rollout of %s failed", target)
	case RolledBack:
		text = fmt.Sprintf("Rolled back %s to %s", target, e.To)
	case Failed:
		text = "Could not update " + target
	default:
		text = fmt.Sprintf("%s: %s", e.Type, target)
	}

	if e.Detail != "" {
		text += ": " + e.Detail
	}

	if e.DryRun {
		text = "[dry run] " + text
	}

	return text
}

// shortDigestLength is how many hex characters of a digest a message shows.
const shortDigestLength = 12

func short(digest string) string {
	digest = strings.TrimPrefix(digest, "sha256:")
	if len(digest) > shortDigestLength {
		return digest[:shortDigestLength]
	}

	if digest == "" {
		return "(none)"
	}

	return digest
}

// Channel configures one destination.
type Channel struct {
	// Type is "slack", "telegram" or "webhook".
	Type string `json:"type" koanf:"type" validate:"required,oneof=slack telegram webhook"`
	// URL is the Slack incoming-webhook URL or the generic webhook URL.
	URL string `json:"url" koanf:"url"`
	// Token and ChatID configure Telegram.
	Token  string `json:"token"   koanf:"token"`
	ChatID string `json:"chat_id" koanf:"chat_id"`
	// Events limits which event types are sent; empty means all of them.
	Events []string `json:"events" koanf:"events" validate:"dive,oneof=restarted tag_updated rollout_succeeded rollout_failed rolled_back failed"` //nolint:lll
}

// Config is the notification configuration: any number of channels.
type Config struct {
	Channels []Channel `json:"channels" koanf:"channels" validate:"dive"`
}

// Sender delivers an event to one destination.
type Sender interface {
	Send(ctx context.Context, event Event) error
}

// Notifier fans events out to every configured channel.
type Notifier struct {
	targets []target
	logger  *slog.Logger
	wg      sync.WaitGroup
}

type target struct {
	name   string
	sender Sender
	events []EventType // empty: all
}

const sendTimeout = 10 * time.Second

// errorBodyLimit is how many bytes of an error response go into the error.
const errorBodyLimit = 512

// New builds a Notifier from the configuration. Environment variables in URLs
// and tokens ("${SLACK_URL}") are expanded here, so secrets can stay out of
// config.toml.
func New(cfg Config, logger *slog.Logger) (*Notifier, error) {
	client := &http.Client{Timeout: sendTimeout} //nolint:exhaustruct_v5
	notifier := &Notifier{targets: nil, logger: logger, wg: sync.WaitGroup{}}

	for i, channel := range cfg.Channels {
		var sender Sender

		switch channel.Type {
		case TypeSlack:
			sender = &slack{url: os.ExpandEnv(channel.URL), client: client}
		case TypeWebhook:
			sender = &webhook{url: os.ExpandEnv(channel.URL), client: client}
		case TypeTelegram:
			sender = &telegram{
				base:   "https://api.telegram.org",
				token:  os.ExpandEnv(channel.Token),
				chatID: os.ExpandEnv(channel.ChatID),
				client: client,
			}
		default:
			return nil, fmt.Errorf("%w: notify.channels[%d]: unknown type %q", ErrConfig, i, channel.Type)
		}

		events := make([]EventType, 0, len(channel.Events))
		for _, name := range channel.Events {
			events = append(events, EventType(name))
		}

		notifier.targets = append(notifier.targets, target{
			name:   fmt.Sprintf("%s#%d", channel.Type, i),
			sender: sender,
			events: events,
		})
	}

	return notifier, nil
}

// ErrConfig is returned for unusable channel configuration.
var ErrConfig = errors.New("invalid notification config")

// Enabled reports whether any channel is configured.
func (n *Notifier) Enabled() bool {
	return n != nil && len(n.targets) > 0
}

// Notify sends the event to every interested channel without blocking the
// caller. A failing channel is logged and never affects the others.
func (n *Notifier) Notify(ctx context.Context, event Event) {
	if !n.Enabled() {
		return
	}

	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}

	for _, t := range n.targets {
		if len(t.events) > 0 && !slices.Contains(t.events, event.Type) {
			continue
		}

		n.wg.Go(func() {
			// Detach from the caller's cancellation: a shutdown should still
			// get its "rollout failed" message out, but not hang forever.
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTimeout)
			defer cancel()

			if err := t.sender.Send(sendCtx, event); err != nil {
				n.logger.Error("Failed to send notification",
					slog.String("channel", t.name),
					slog.String("event", string(event.Type)),
					slog.String("error", err.Error()),
				)
			}
		})
	}
}

// Wait blocks until every notification handed to Notify has been delivered or
// has failed.
func (n *Notifier) Wait() {
	if n != nil {
		n.wg.Wait()
	}
}

// AllEvents lists every event type, for documentation and validation.
func AllEvents() []EventType {
	return []EventType{Restarted, TagUpdated, RolloutSucceeded, RolloutFailed, RolledBack, Failed}
}

func post(ctx context.Context, client *http.Client, endpoint string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encoding payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("sending request: %w", redactURL(err))
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))

		return fmt.Errorf("%w: %s: %s", ErrStatus, resp.Status, strings.TrimSpace(string(detail)))
	}

	return nil
}

// ErrStatus is returned when a destination answers with a non-2xx status.
var ErrStatus = errors.New("unexpected response")

// redactURL removes the request URL from client errors: for Slack and
// Telegram the URL is the credential.
func redactURL(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}

	return err
}

type slack struct {
	url    string
	client *http.Client
}

func (s *slack) Send(ctx context.Context, event Event) error {
	return post(ctx, s.client, s.url, map[string]string{"text": event.Text()})
}

type webhook struct {
	url    string
	client *http.Client
}

func (w *webhook) Send(ctx context.Context, event Event) error {
	return post(ctx, w.client, w.url, struct {
		Event

		Message string `json:"message"`
	}{Event: event, Message: event.Text()})
}

type telegram struct {
	base   string
	token  string
	chatID string
	client *http.Client
}

func (t *telegram) Send(ctx context.Context, event Event) error {
	return post(ctx, t.client, t.base+"/bot"+t.token+"/sendMessage", map[string]string{
		"chat_id": t.chatID,
		"text":    event.Text(),
	})
}
