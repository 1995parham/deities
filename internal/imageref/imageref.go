// Package imageref parses container image references such as
// "nginx", "myorg/myapp:stable" or "ghcr.io/me/app@sha256:..." into their
// registry, repository, tag and digest, applying Docker's defaulting rules.
package imageref

import (
	"errors"
	"fmt"
	"strings"
)

// DockerHubHost is the canonical registry host used for Docker Hub.
const DockerHubHost = "index.docker.io"

// ErrInvalid is returned for references that cannot be parsed.
var ErrInvalid = errors.New("invalid image reference")

// Ref is a parsed image reference. Registry is always a normalized host and
// Repository is always fully qualified (Docker Hub official images carry the
// "library/" prefix). Tag defaults to "latest" unless a digest is present.
type Ref struct {
	Registry   string
	Repository string
	Tag        string
	Digest     string
}

// NormalizeRegistry strips a URL scheme and trailing slash from a registry
// address and maps the various Docker Hub host names to DockerHubHost. The
// empty string means Docker Hub.
func NormalizeRegistry(registry string) string {
	registry = strings.TrimSpace(registry)
	registry = strings.TrimPrefix(registry, "https://")
	registry = strings.TrimPrefix(registry, "http://")
	registry = strings.TrimSuffix(registry, "/")

	switch registry {
	case "", "docker.io", "registry-1.docker.io", "registry.hub.docker.com", DockerHubHost:
		return DockerHubHost
	default:
		return registry
	}
}

// Parse parses an image reference.
func Parse(text string) (Ref, error) {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, " \t\n") {
		return Ref{}, fmt.Errorf("%w: %q", ErrInvalid, text)
	}

	var out Ref

	rest, digest, err := cutDigest(text)
	if err != nil {
		return Ref{}, err
	}

	out.Digest = digest

	registry := ""

	if first, remainder, found := strings.Cut(rest, "/"); found && looksLikeHost(first) {
		registry, rest = first, remainder
	}

	rest, out.Tag, err = cutTag(rest, text)
	if err != nil {
		return Ref{}, err
	}

	if rest == "" || strings.HasSuffix(rest, "/") {
		return Ref{}, fmt.Errorf("%w: %q", ErrInvalid, text)
	}

	return fillDefaults(out, registry, rest), nil
}

// cutDigest splits text at its "@" into the rest and the digest, which is
// empty when text has none.
func cutDigest(text string) (string, string, error) {
	rest, digest, hasDigest := strings.Cut(text, "@")
	if hasDigest && !strings.Contains(digest, ":") {
		return "", "", fmt.Errorf("%w: %q has a malformed digest", ErrInvalid, text)
	}

	return rest, digest, nil
}

// cutTag splits rest into the repository and the tag, which is empty when
// rest has none. text is the full reference, for the error.
func cutTag(rest, text string) (string, string, error) {
	// A tag is whatever follows the last ':' of the final path segment.
	colon := strings.LastIndex(rest, ":")
	if colon <= strings.LastIndex(rest, "/") {
		return rest, "", nil
	}

	tag := rest[colon+1:]
	if tag == "" {
		return "", "", fmt.Errorf("%w: %q has an empty tag", ErrInvalid, text)
	}

	return rest[:colon], tag, nil
}

// fillDefaults sets the registry and the repository of r the way Docker
// does: an empty registry is Docker Hub, an official Docker Hub image lives
// under "library/", and a reference with neither tag nor digest is "latest".
func fillDefaults(r Ref, registry, repository string) Ref {
	r.Registry = NormalizeRegistry(registry)
	r.Repository = repository

	if r.Registry == DockerHubHost && !strings.Contains(r.Repository, "/") {
		r.Repository = "library/" + r.Repository
	}

	if r.Tag == "" && r.Digest == "" {
		r.Tag = "latest"
	}

	return r
}

// looksLikeHost reports whether the first path component names a registry
// rather than a Docker Hub user, using the rule Docker itself applies.
func looksLikeHost(component string) bool {
	return strings.ContainsAny(component, ".:") || component == "localhost"
}

// Name returns "registry/repository" without a tag or digest.
func (r Ref) Name() string {
	return r.Registry + "/" + r.Repository
}

// Key identifies the tag being tracked, e.g. "index.docker.io/library/nginx:latest".
func (r Ref) Key() string {
	return r.Name() + ":" + r.Tag
}

// WithTag returns a copy of r that points at tag and drops any digest.
func (r Ref) WithTag(tag string) Ref {
	r.Tag, r.Digest = tag, ""

	return r
}

// String renders the reference the way it is passed to a registry client.
func (r Ref) String() string {
	out := r.Name()
	if r.Tag != "" {
		out += ":" + r.Tag
	}

	if r.Digest != "" {
		out += "@" + r.Digest
	}

	return out
}

// Spec renders the reference the way a user would write it in a pod spec:
// Docker Hub's host and "library/" prefix are left out.
func (r Ref) Spec() string {
	repository := r.Repository
	out := ""

	if r.Registry == DockerHubHost {
		repository = strings.TrimPrefix(repository, "library/")
	} else {
		out = r.Registry + "/"
	}

	out += repository
	if r.Tag != "" {
		out += ":" + r.Tag
	}

	if r.Digest != "" {
		out += "@" + r.Digest
	}

	return out
}

// Matches reports whether filter, as found in a registry webhook payload
// ("myorg/myapp", "library/nginx", "nginx" or "ghcr.io/me/app"), names this
// image's repository. An empty filter matches everything.
func (r Ref) Matches(filter string) bool {
	filter = strings.ToLower(strings.TrimSpace(filter))
	if filter == "" {
		return true
	}

	filter = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(filter, "https://"), "http://"), "/")
	repository := strings.ToLower(r.Repository)

	return filter == repository ||
		filter == strings.ToLower(r.Name()) ||
		(r.Registry == DockerHubHost && "library/"+filter == repository)
}

// ReplaceTag returns spec, an image reference as written in a pod spec, with
// its tag replaced, leaving everything else (registry spelling, repository) as
// the user wrote it. A digest, if any, is dropped.
func ReplaceTag(spec, tag string) string {
	spec, _, _ = strings.Cut(spec, "@")

	if colon := strings.LastIndex(spec, ":"); colon > strings.LastIndex(spec, "/") {
		spec = spec[:colon]
	}

	return spec + ":" + tag
}
