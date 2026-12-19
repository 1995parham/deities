package policy_test

import (
	"testing"

	"github.com/1995parham/deities/internal/policy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseEmpty(t *testing.T) {
	t.Parallel()

	opts, err := policy.Parse(nil)
	require.NoError(t, err)

	assert.True(t, opts.Watches("anything"))
	assert.False(t, opts.TracksTags())
	assert.Nil(t, opts.DryRun)
	assert.Nil(t, opts.Rollback)
	assert.True(t, policy.Resolve(opts.DryRun, true))
	assert.False(t, policy.Resolve(opts.Rollback, false))
}

func TestParseAll(t *testing.T) {
	t.Parallel()

	opts, err := policy.Parse(map[string]string{
		policy.AnnotationContainers: " app , sidecar,, ",
		policy.AnnotationSemver:     "^1.2",
		policy.AnnotationTagPattern: `^\d+\.\d+\.\d+$`,
		policy.AnnotationDryRun:     "true",
		policy.AnnotationRollback:   "false",
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"app", "sidecar"}, opts.Containers)
	assert.True(t, opts.Watches("app"))
	assert.False(t, opts.Watches("istio-proxy"))
	assert.True(t, opts.TracksTags())
	assert.Equal(t, "^1.2", opts.Semver.String())
	assert.True(t, opts.TagPattern.MatchString("1.2.3"))
	assert.True(t, policy.Resolve(opts.DryRun, false))
	assert.False(t, policy.Resolve(opts.Rollback, true), "an explicit false beats the global default")
}

func TestParseRejectsBadAnnotations(t *testing.T) {
	t.Parallel()

	for key, value := range map[string]string{
		policy.AnnotationSemver:     "not a constraint",
		policy.AnnotationTagPattern: "([unclosed",
		policy.AnnotationDryRun:     "maybe",
		policy.AnnotationRollback:   "2",
	} {
		_, err := policy.Parse(map[string]string{key: value})
		require.ErrorIs(t, err, policy.ErrInvalidAnnotation, key)
		assert.Contains(t, err.Error(), key)
	}
}

func TestIsWatched(t *testing.T) {
	t.Parallel()

	assert.True(t, policy.IsWatched(map[string]string{policy.LabelWatch: "true"}))
	assert.False(t, policy.IsWatched(map[string]string{policy.LabelWatch: "false"}))
	assert.False(t, policy.IsWatched(map[string]string{policy.LabelWatch: "yes please"}))
	assert.False(t, policy.IsWatched(nil))
}
