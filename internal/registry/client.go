package registry

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/1995parham/deities/internal/dockerconfig"
	"github.com/1995parham/deities/internal/imageref"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

type Client struct {
	logger *slog.Logger
}

func NewClient(logger *slog.Logger) *Client {
	return &Client{logger: logger}
}

func Provide(logger *slog.Logger) *Client {
	return NewClient(logger)
}

// GetImageDigest returns the digest that a configured image's tag currently
// points to.
func (c *Client) GetImageDigest(ctx context.Context, img *Image, reg *Registry) (string, error) {
	return c.Digest(ctx, img.Ref(reg), c.AuthFor(reg))
}

// Digest returns the digest that ref's tag currently points to. It issues a
// HEAD request, so the image itself is never downloaded (and, on Docker Hub,
// the request does not count against the pull rate limit).
func (c *Client) Digest(ctx context.Context, ref imageref.Ref, auth authn.Authenticator) (string, error) {
	parsed, err := name.ParseReference(ref.String())
	if err != nil {
		return "", fmt.Errorf("invalid image reference %s: %w", ref, err)
	}

	desc, err := remote.Head(parsed, remote.WithAuth(auth), remote.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("failed to get image %s: %w", ref, err)
	}

	return desc.Digest.String(), nil
}

// Tags lists the tags of ref's repository.
func (c *Client) Tags(ctx context.Context, ref imageref.Ref, auth authn.Authenticator) ([]string, error) {
	repository, err := name.NewRepository(ref.Name())
	if err != nil {
		return nil, fmt.Errorf("invalid repository %s: %w", ref.Name(), err)
	}

	tags, err := remote.List(repository, remote.WithAuth(auth), remote.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("failed to list tags of %s: %w", ref.Name(), err)
	}

	return tags, nil
}

// AuthFor returns the authenticator for a configured registry. "${VAR}" in the
// credentials is expanded from the environment, which is how the Helm chart
// passes secrets in.
func (c *Client) AuthFor(reg *Registry) authn.Authenticator {
	if reg == nil || reg.Auth == nil || reg.Auth.Username == "" {
		return authn.Anonymous
	}

	return &authn.Basic{
		Username: os.ExpandEnv(reg.Auth.Username),
		Password: os.ExpandEnv(reg.Auth.Password),
	}
}

// AuthFromCredentials turns credentials read from a pull secret into an
// authenticator.
func AuthFromCredentials(creds dockerconfig.Credentials) authn.Authenticator {
	return &authn.Basic{Username: creds.Username, Password: creds.Password}
}

// Anonymous is the authenticator for registries that need no credentials.
func Anonymous() authn.Authenticator {
	return authn.Anonymous
}
