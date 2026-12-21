// Package state remembers what Deities has seen and done, so that a restart of
// Deities itself does not forget it. By default the state lives in memory; it
// can also be kept in a file or in a Kubernetes ConfigMap.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Backend names accepted in the configuration.
const (
	BackendMemory    = "memory"
	BackendFile      = "file"
	BackendConfigMap = "configmap"
)

// Config selects and configures the backend.
type Config struct {
	// Backend is "memory" (the default), "file" or "configmap".
	Backend string `json:"backend" koanf:"backend" validate:"omitempty,oneof=memory file configmap"`
	// Path is the file used by the "file" backend.
	Path string `json:"path" koanf:"path"`
	// Namespace and Name locate the ConfigMap used by the "configmap" backend.
	Namespace string `json:"namespace" koanf:"namespace" validate:"omitempty,k8s_label"`
	Name      string `json:"name"      koanf:"name"      validate:"omitempty,k8s_subdomain"`
}

// Snapshot is everything that is persisted.
type Snapshot struct {
	// Digests maps an image key ("registry/repo:tag") to the digest last seen
	// in the registry.
	Digests map[string]string `json:"digests"`
	// Acted maps a container ("Kind/namespace/name/container") to the digest
	// Deities last restarted it for. It stops a restart from being repeated for
	// a digest that has already been rolled out, or that failed to.
	Acted map[string]string `json:"acted"`
	// Rejected holds tags that failed to roll out ("Kind/ns/name/container@tag"
	// mapped to when), so that a semver update does not pick them again.
	Rejected map[string]string `json:"rejected"`
}

func newSnapshot() Snapshot {
	return Snapshot{
		Digests:  map[string]string{},
		Acted:    map[string]string{},
		Rejected: map[string]string{},
	}
}

func (s Snapshot) normalized() Snapshot {
	if s.Digests == nil {
		s.Digests = map[string]string{}
	}

	if s.Acted == nil {
		s.Acted = map[string]string{}
	}

	if s.Rejected == nil {
		s.Rejected = map[string]string{}
	}

	return s
}

func (s Snapshot) clone() Snapshot {
	return Snapshot{
		Digests:  maps.Clone(s.Digests),
		Acted:    maps.Clone(s.Acted),
		Rejected: maps.Clone(s.Rejected),
	}
}

// Backend persists snapshots.
type Backend interface {
	// Load returns the stored snapshot, or an empty one if there is none yet.
	Load(ctx context.Context) (Snapshot, error)
	Save(ctx context.Context, snapshot Snapshot) error
}

// Memory is a Backend that persists nothing.
type Memory struct{}

// Load implements Backend.
func (Memory) Load(context.Context) (Snapshot, error) { return newSnapshot(), nil }

// Save implements Backend.
func (Memory) Save(context.Context, Snapshot) error { return nil }

// File is a Backend that keeps the snapshot in a JSON file. Writes go through a
// temporary file and a rename, so a crash never leaves a half-written state.
type File struct {
	Path string
}

// Load implements Backend.
func (f File) Load(context.Context) (Snapshot, error) {
	data, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return newSnapshot(), nil
	}

	if err != nil {
		return Snapshot{}, fmt.Errorf("reading state file: %w", err)
	}

	return Decode(data)
}

// Save implements Backend.
func (f File) Save(_ context.Context, snapshot Snapshot) error {
	data, err := Encode(snapshot)
	if err != nil {
		return err
	}

	dir := filepath.Dir(f.Path)

	temp, err := os.CreateTemp(dir, ".deities-state-*")
	if err != nil {
		return fmt.Errorf("creating temporary state file: %w", err)
	}

	defer func() { _ = os.Remove(temp.Name()) }() // no-op once renamed

	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()

		return fmt.Errorf("writing state file: %w", err)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("closing state file: %w", err)
	}

	if err := os.Rename(temp.Name(), f.Path); err != nil {
		return fmt.Errorf("replacing state file: %w", err)
	}

	return nil
}

// Encode serializes a snapshot.
func Encode(snapshot Snapshot) ([]byte, error) {
	data, err := json.MarshalIndent(snapshot.normalized(), "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding state: %w", err)
	}

	return data, nil
}

// Decode parses a serialized snapshot.
func Decode(data []byte) (Snapshot, error) {
	var snapshot Snapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return Snapshot{}, fmt.Errorf("decoding state: %w", err)
	}

	return snapshot.normalized(), nil
}

// Store is the in-memory working copy of the state. It is safe for concurrent
// use, and writes through to its Backend when Flush is called.
type Store struct {
	mu       sync.Mutex
	snapshot Snapshot
	backend  Backend
	dirty    bool
	now      func() time.Time
}

// NewStore creates a Store over the given backend; nil means Memory.
func NewStore(backend Backend) *Store {
	if backend == nil {
		backend = Memory{}
	}

	return &Store{
		mu:       sync.Mutex{},
		snapshot: newSnapshot(),
		backend:  backend,
		dirty:    false,
		now:      time.Now,
	}
}

// Load replaces the working copy with what the backend holds.
func (s *Store) Load(ctx context.Context) error {
	snapshot, err := s.backend.Load(ctx)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.snapshot = snapshot.normalized()
	s.dirty = false
	s.mu.Unlock()

	return nil
}

// Flush writes the working copy to the backend if anything changed.
func (s *Store) Flush(ctx context.Context) error {
	s.mu.Lock()

	if !s.dirty {
		s.mu.Unlock()

		return nil
	}

	snapshot := s.snapshot.clone()
	s.mu.Unlock()

	if err := s.backend.Save(ctx, snapshot); err != nil {
		return err
	}

	s.mu.Lock()
	// Anything changed while saving will have set dirty again; only clear it
	// when the saved copy is still the current one.
	s.dirty = !maps.Equal(snapshot.Digests, s.snapshot.Digests) ||
		!maps.Equal(snapshot.Acted, s.snapshot.Acted) ||
		!maps.Equal(snapshot.Rejected, s.snapshot.Rejected)
	s.mu.Unlock()

	return nil
}

// Digest returns the digest last recorded for an image key.
func (s *Store) Digest(imageKey string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	digest, ok := s.snapshot.Digests[imageKey]

	return digest, ok
}

// SetDigest records the digest seen for an image key.
func (s *Store) SetDigest(imageKey, digest string) {
	s.set(s.snapshot.Digests, imageKey, digest)
}

// Acted returns the digest a container was last restarted for.
func (s *Store) Acted(containerKey string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	digest, ok := s.snapshot.Acted[containerKey]

	return digest, ok
}

// SetActed records that a container was restarted for a digest.
func (s *Store) SetActed(containerKey, digest string) {
	s.set(s.snapshot.Acted, containerKey, digest)
}

// Reject remembers that a tag failed to roll out for a container.
func (s *Store) Reject(containerKey, tag string) {
	s.set(s.snapshot.Rejected, containerKey+"@"+tag, s.now().UTC().Format(time.RFC3339))
}

// RejectedTags returns the tags that failed to roll out for a container.
func (s *Store) RejectedTags(containerKey string) map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	prefix := containerKey + "@"
	out := map[string]struct{}{}

	for key := range s.snapshot.Rejected {
		if tag, found := strings.CutPrefix(key, prefix); found {
			out[tag] = struct{}{}
		}
	}

	return out
}

// set stores a value and marks the store dirty if it actually changed. The
// map must belong to s.snapshot.
func (s *Store) set(target map[string]string, key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if current, ok := target[key]; ok && current == value {
		return
	}

	target[key] = value
	s.dirty = true
}
