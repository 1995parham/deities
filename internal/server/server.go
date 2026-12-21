// Package server is Deities' small HTTP surface: health probes for Kubernetes,
// a Prometheus metrics endpoint, and an optional webhook that lets a registry
// announce a push so that the update is picked up immediately instead of at the
// next polling interval.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/1995parham/deities/internal/imageref"
	"github.com/1995parham/deities/internal/metrics"
)

const (
	maxWebhookBody    = 1 << 20
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

// Config configures the HTTP server.
type Config struct {
	// Address to listen on, e.g. ":8080". Empty disables the server.
	Address string `json:"address" koanf:"address"`
	// WebhookToken enables POST /webhook and is the secret callers must
	// present, as "Authorization: Bearer <token>", "X-Deities-Token: <token>"
	// or "?token=<token>" (registries that cannot set headers). The webhook is
	// disabled while this is empty. "${VAR}" is expanded from the environment.
	WebhookToken string `json:"webhook_token" koanf:"webhook_token"` //nolint:gosec // a setting, not a secret literal.
}

// Controller is what the server needs from the controller.
type Controller interface {
	// Trigger asks for an immediate check of images in the named repository
	// ("" means all). It never blocks and reports whether a check was queued.
	Trigger(repository string) bool
	// Ready reports whether the first check cycle has completed.
	Ready() bool
}

// Server serves probes, metrics and the webhook.
type Server struct {
	cfg      Config
	token    string
	ctrl     Controller
	metrics  *metrics.Metrics
	logger   *slog.Logger
	http     *http.Server
	listener net.Listener
}

// New creates the server; call Start to listen.
func New(cfg Config, ctrl Controller, m *metrics.Metrics, logger *slog.Logger) *Server {
	server := &Server{
		cfg:      cfg,
		token:    os.ExpandEnv(cfg.WebhookToken),
		ctrl:     ctrl,
		metrics:  m,
		logger:   logger,
		http:     nil,
		listener: nil,
	}

	server.http = &http.Server{ //nolint:exhaustruct_v5
		Addr:              cfg.Address,
		Handler:           server.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	return server
}

// Enabled reports whether the server has an address to listen on.
func (s *Server) Enabled() bool { return s.cfg.Address != "" }

// WebhookEnabled reports whether POST /webhook is served.
func (s *Server) WebhookEnabled() bool { return s.token != "" }

// Handler returns the HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})

	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !s.ctrl.Ready() {
			http.Error(w, "first check has not completed yet", http.StatusServiceUnavailable)

			return
		}

		_, _ = io.WriteString(w, "ok\n")
	})

	if s.metrics != nil {
		mux.Handle("GET /metrics", s.metrics.Registry.Handler())
	}

	if s.WebhookEnabled() {
		mux.HandleFunc("POST /webhook", s.handleWebhook)
	}

	return mux
}

// Start listens and serves in the background. Listening happens before it
// returns, so a port that is already taken is reported as an error. ctx only
// bounds the listen, not the serving.
func (s *Server) Start(ctx context.Context) error {
	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(ctx, "tcp", s.cfg.Address)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", s.cfg.Address, err)
	}

	s.listener = listener

	go func() {
		if err := s.http.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("HTTP server failed", slog.String("error", err.Error()))
		}
	}()

	s.logger.Info("HTTP server listening",
		slog.String("address", listener.Addr().String()),
		slog.Bool("webhook", s.WebhookEnabled()),
	)

	return nil
}

// Addr returns the address the server is listening on, once started.
func (s *Server) Addr() string {
	if s.listener == nil {
		return ""
	}

	return s.listener.Addr().String()
}

// Shutdown stops the server, letting in-flight requests finish.
func (s *Server) Shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()

	if err := s.http.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutting down HTTP server: %w", err)
	}

	return nil
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.count("unauthorized")
		http.Error(w, "unauthorized", http.StatusUnauthorized)

		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		s.count("bad_request")
		http.Error(w, "unreadable body", http.StatusBadRequest)

		return
	}

	event, err := ParsePayload(body)
	if err != nil {
		s.count("bad_request")
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	queued := s.ctrl.Trigger(event.Repository)

	result := "accepted"
	if !queued {
		// The queue is full, which means a check is already waiting to run
		// and will see this push too.
		result = "coalesced"
	}

	s.count(result)
	s.logger.Info("Webhook received",
		slog.String("repository", event.Repository),
		slog.String("tag", event.Tag),
		slog.String("result", result),
	)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)

	if err := json.NewEncoder(w).Encode(map[string]string{"status": result, "repository": event.Repository}); err != nil {
		s.logger.Error("Failed to write the webhook response", slog.String("error", err.Error()))
	}
}

func (s *Server) count(result string) {
	if s.metrics != nil {
		s.metrics.Webhooks.Inc(result)
	}
}

func (s *Server) authorized(r *http.Request) bool {
	presented := r.Header.Get("X-Deities-Token")

	if bearer, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found {
		presented = bearer
	}

	if presented == "" {
		presented = r.URL.Query().Get("token")
	}

	return subtle.ConstantTimeCompare([]byte(presented), []byte(s.token)) == 1
}

// PushEvent is what a webhook payload says was pushed.
type PushEvent struct {
	// Repository is "" when the payload did not say, which means "check
	// everything".
	Repository string
	Tag        string
}

// webhookPayload holds the fields of every payload that ParsePayload reads.
type webhookPayload struct {
	Repository json.RawMessage `json:"repository"`
	Image      string          `json:"image"`
	Tag        string          `json:"tag"`
	PushData   struct {
		Tag string `json:"tag"`
	} `json:"push_data"`
	EventData struct {
		Repository struct {
			RepoFullName string `json:"repo_full_name"`
		} `json:"repository"`
		Resources []struct {
			Tag string `json:"tag"`
		} `json:"resources"`
	} `json:"event_data"`
	Package struct {
		Name           string `json:"name"`
		Namespace      string `json:"namespace"`
		PackageVersion struct {
			ContainerMetadata struct {
				Tag struct {
					Name string `json:"name"`
				} `json:"tag"`
			} `json:"container_metadata"`
		} `json:"package_version"`
	} `json:"package"`
}

// ParsePayload extracts the pushed repository from the payloads of the
// registries people commonly use:
//
//   - Docker Hub: {"repository": {"repo_name": "myorg/myapp"}, "push_data": {"tag": "latest"}}
//   - Harbor: {"event_data": {"repository": {"repo_full_name": "lib/app"}, "resources": [{"tag": "v1"}]}}
//   - GitHub Packages (package event): {"package": {"namespace": "me", "name": "app", ...}}
//   - generic: {"repository": "myorg/myapp", "tag": "latest"} or {"image": "ghcr.io/me/app:v1"}
//
// A well-formed JSON body that matches none of them is not an error: it yields
// an empty Repository, and the controller checks everything.
func ParsePayload(body []byte) (PushEvent, error) {
	var payload webhookPayload

	if len(strings.TrimSpace(string(body))) == 0 {
		return PushEvent{Repository: "", Tag: ""}, nil
	}

	if err := json.Unmarshal(body, &payload); err != nil {
		return PushEvent{}, fmt.Errorf("body is not valid JSON: %w", err)
	}

	event := PushEvent{Repository: "", Tag: firstNonEmpty(payload.Tag, payload.PushData.Tag)}

	name := repositoryName(payload.Repository)

	switch {
	case name != "":
		event.Repository = name
	case payload.EventData.Repository.RepoFullName != "":
		event.Repository = payload.EventData.Repository.RepoFullName

		if len(payload.EventData.Resources) > 0 && event.Tag == "" {
			event.Tag = payload.EventData.Resources[0].Tag
		}
	case payload.Package.Name != "":
		event.Repository = "ghcr.io/" + strings.ToLower(payload.Package.Namespace) + "/" + payload.Package.Name
		event.Tag = firstNonEmpty(event.Tag, payload.Package.PackageVersion.ContainerMetadata.Tag.Name)
	case payload.Image != "":
		ref, err := imageref.Parse(payload.Image)
		if err != nil {
			return PushEvent{}, fmt.Errorf("image: %w", err)
		}

		event.Repository = ref.Name()
		event.Tag = firstNonEmpty(event.Tag, ref.Tag)
	}

	return event, nil
}

// repositoryName reads the "repository" field of a payload, which is either
// the name itself or a Docker Hub object that holds it in "repo_name".
func repositoryName(raw json.RawMessage) string {
	var name string
	if json.Unmarshal(raw, &name) != nil {
		var object struct {
			RepoName string `json:"repo_name"`
		}

		_ = json.Unmarshal(raw, &object)
		name = object.RepoName
	}

	return name
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}

	return ""
}
