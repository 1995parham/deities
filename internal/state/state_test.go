package state_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/1995parham/deities/internal/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreBasics(t *testing.T) {
	t.Parallel()

	store := state.NewStore(nil)

	_, ok := store.Digest("img")
	assert.False(t, ok)

	store.SetDigest("img", "sha256:a")
	store.SetActed("Deployment/ns/app/web", "sha256:a")
	store.Reject("Deployment/ns/app/web", "1.2.0")
	store.Reject("Deployment/ns/app/web", "1.3.0")
	store.Reject("Deployment/ns/other/web", "9.9.9")

	digest, ok := store.Digest("img")
	assert.True(t, ok)
	assert.Equal(t, "sha256:a", digest)

	acted, ok := store.Acted("Deployment/ns/app/web")
	assert.True(t, ok)
	assert.Equal(t, "sha256:a", acted)

	assert.Equal(t,
		map[string]struct{}{"1.2.0": {}, "1.3.0": {}},
		store.RejectedTags("Deployment/ns/app/web"),
		"rejections are per container",
	)
}

func TestFilePersistsAcrossStores(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	backend := state.File{Path: path}

	first := state.NewStore(backend)
	require.NoError(t, first.Load(t.Context()), "a missing file is an empty state")

	first.SetDigest("img", "sha256:a")
	first.SetActed("Deployment/ns/app/web", "sha256:a")
	first.Reject("Deployment/ns/app/web", "1.2.0")
	require.NoError(t, first.Flush(t.Context()))

	second := state.NewStore(backend)
	require.NoError(t, second.Load(t.Context()))

	digest, ok := second.Digest("img")
	assert.True(t, ok)
	assert.Equal(t, "sha256:a", digest)

	acted, ok := second.Acted("Deployment/ns/app/web")
	assert.True(t, ok)
	assert.Equal(t, "sha256:a", acted)
	assert.Contains(t, second.RejectedTags("Deployment/ns/app/web"), "1.2.0")
}

func TestFlushOnlyWritesWhenChanged(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	store := state.NewStore(state.File{Path: path})

	require.NoError(t, store.Flush(t.Context()))
	assert.NoFileExists(t, path, "nothing changed, nothing written")

	store.SetDigest("img", "sha256:a")
	require.NoError(t, store.Flush(t.Context()))
	assert.FileExists(t, path)

	require.NoError(t, os.Remove(path))
	store.SetDigest("img", "sha256:a") // same value: not a change
	require.NoError(t, store.Flush(t.Context()))
	assert.NoFileExists(t, path)
}

func TestFileLoadRejectsCorruptState(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))

	require.Error(t, state.NewStore(state.File{Path: path}).Load(t.Context()))
}

func TestDecodeFillsMissingMaps(t *testing.T) {
	t.Parallel()

	snapshot, err := state.Decode([]byte(`{"digests":{"a":"b"}}`))
	require.NoError(t, err)

	assert.Equal(t, map[string]string{"a": "b"}, snapshot.Digests)
	assert.NotNil(t, snapshot.Acted)
	assert.NotNil(t, snapshot.Rejected)
}
