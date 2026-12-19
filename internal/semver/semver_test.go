package semver_test

import (
	"regexp"
	"testing"

	"github.com/1995parham/deities/internal/semver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Parallel()

	for input, want := range map[string]string{
		"1.2.3":        "1.2.3",
		"v1.2.3":       "1.2.3",
		"1.2":          "1.2.0",
		"7":            "7.0.0",
		"2.0.0-rc.1":   "2.0.0-rc.1",
		"1.2.3+build5": "1.2.3",
	} {
		version, err := semver.Parse(input)
		require.NoError(t, err, input)
		assert.Equal(t, want, version.String(), input)
	}

	for _, input := range []string{"", "latest", "stable", "1.2.3.4", "01.2.3", "1.x", "1.2.3-", "alpine"} {
		_, err := semver.Parse(input)
		require.ErrorIs(t, err, semver.ErrInvalidVersion, input)
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()

	ordered := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-beta", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0"}

	for i := range ordered {
		for j := range ordered {
			left, err := semver.Parse(ordered[i])
			require.NoError(t, err)

			right, err := semver.Parse(ordered[j])
			require.NoError(t, err)

			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}

			assert.Equal(t, want, left.Compare(right), "%s vs %s", ordered[i], ordered[j])
		}
	}
}

func TestConstraints(t *testing.T) {
	t.Parallel()

	cases := []struct {
		expression string
		accept     []string
		reject     []string
	}{
		{"^1.2", []string{"1.2.0", "1.9.9"}, []string{"1.1.9", "2.0.0", "1.3.0-rc.1"}},
		{"^1.2.3", []string{"1.2.3", "1.99.0"}, []string{"1.2.2", "2.0.0"}},
		{"^0.2.3", []string{"0.2.3", "0.2.9"}, []string{"0.3.0", "0.2.2"}},
		{"^0.0.3", []string{"0.0.3"}, []string{"0.0.4", "0.0.2"}},
		{"~1.2.3", []string{"1.2.3", "1.2.99"}, []string{"1.3.0", "1.2.2"}},
		{"~1", []string{"1.0.0", "1.9.0"}, []string{"2.0.0"}},
		{"1.2", []string{"1.2.0", "1.2.7"}, []string{"1.3.0", "1.1.9"}},
		{"1.x", []string{"1.0.0", "1.8.2"}, []string{"2.0.0", "0.9.0"}},
		{"1.2.3", []string{"1.2.3"}, []string{"1.2.4"}},
		{"*", []string{"0.0.1", "9.9.9"}, []string{"1.0.0-rc.1"}},
		{">=1.0, <2.0", []string{"1.0.0", "1.9.9"}, []string{"0.9.0", "2.0.0"}},
		{">= 1.0 < 2.0", []string{"1.5.0"}, []string{"2.0.0"}},
		{"!=1.5.0", []string{"1.4.0", "1.6.0"}, []string{"1.5.0"}},
		{"1.x || >=3", []string{"1.4.0", "3.0.0", "4.1.0"}, []string{"2.0.0"}},
		{">=2.0.0-rc.1", []string{"2.0.0-rc.2", "2.0.0"}, []string{"1.9.0"}},
	}

	for _, tc := range cases {
		constraints, err := semver.ParseConstraints(tc.expression)
		require.NoError(t, err, tc.expression)

		for _, text := range tc.accept {
			version, err := semver.Parse(text)
			require.NoError(t, err)
			assert.True(t, constraints.Check(version), "%q should accept %s", tc.expression, text)
		}

		for _, text := range tc.reject {
			version, err := semver.Parse(text)
			require.NoError(t, err)
			assert.False(t, constraints.Check(version), "%q should reject %s", tc.expression, text)
		}
	}
}

func TestParseConstraintsRejectsGarbage(t *testing.T) {
	t.Parallel()

	for _, expression := range []string{"", "   ", "^", ">=latest", "1.2.3.4", "||"} {
		_, err := semver.ParseConstraints(expression)
		require.ErrorIs(t, err, semver.ErrInvalidConstraint, expression)
	}
}

func TestLatest(t *testing.T) {
	t.Parallel()

	tags := []string{"latest", "1.0.0", "1.2.0", "1.10.0", "1.9.9", "2.0.0", "2.1.0-rc.1", "1.11.0-alpine", "v1.3.0"}

	constraints, err := semver.ParseConstraints("^1")
	require.NoError(t, err)

	got, ok := semver.Latest(tags, constraints, nil, nil)
	require.True(t, ok)
	assert.Equal(t, "1.10.0", got, "numeric, not lexical, ordering; pre-releases excluded")

	got, ok = semver.Latest(tags, nil, nil, nil)
	require.True(t, ok)
	assert.Equal(t, "2.0.0", got, "no constraint means newest release")

	skip := map[string]struct{}{"2.0.0": {}}
	got, ok = semver.Latest(tags, nil, nil, skip)
	require.True(t, ok)
	assert.Equal(t, "1.10.0", got, "skipped (rejected) tags are never returned")

	_, ok = semver.Latest([]string{"latest", "stable"}, constraints, nil, nil)
	assert.False(t, ok)
}

func TestLatestWithPattern(t *testing.T) {
	t.Parallel()

	plain := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	tags := []string{"1.0.0", "1.1.0-alpine", "1.1.0", "1.2.0-alpine"}

	got, ok := semver.Latest(tags, nil, plain, nil)
	require.True(t, ok)
	assert.Equal(t, "1.1.0", got, "the pattern keeps variant tags out")

	// Date-like tags are not semantic versions of interest, but they do parse
	// as a single number, so the highest one wins; a pattern alone suffices.
	dates := regexp.MustCompile(`^release-\d{8}$`)

	got, ok = semver.Latest([]string{"release-20260101", "release-20261231", "release-20260630", "latest"}, nil, dates, nil)
	require.True(t, ok)
	assert.Equal(t, "release-20261231", got, "falls back to string ordering")
}

func TestNewer(t *testing.T) {
	t.Parallel()

	assert.True(t, semver.Newer("1.2.0", "1.10.0"), "versions compare numerically")
	assert.False(t, semver.Newer("2.0.0", "1.9.0"), "never a downgrade")
	assert.False(t, semver.Newer("1.2.0", "1.2.0"))
	assert.True(t, semver.Newer("latest", "1.2.0"), "a non-version tag is replaced by a version")
	assert.True(t, semver.Newer("release-1", "release-2"), "plain strings fall back to string order")
	assert.False(t, semver.Newer("release-2", "release-1"), "and are not downgraded either")
}
