package imageref_test

import (
	"testing"

	"github.com/1995parham/deities/internal/imageref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// latestTag is the tag a reference without a tag or digest gets.
	latestTag = "latest"
	// nginxRepository is the Docker Hub repository of the official nginx image.
	nginxRepository = "library/nginx"
)

func TestParse(t *testing.T) {
	t.Parallel()

	cases := map[string]imageref.Ref{
		"nginx": {Registry: imageref.DockerHubHost, Repository: nginxRepository, Tag: latestTag, Digest: ""},
		"nginx:1.27": {
			Registry: imageref.DockerHubHost, Repository: nginxRepository, Tag: "1.27", Digest: "",
		},
		"myorg/myapp:stable": {
			Registry: imageref.DockerHubHost, Repository: "myorg/myapp", Tag: "stable", Digest: "",
		},
		"docker.io/myorg/myapp": {
			Registry: imageref.DockerHubHost, Repository: "myorg/myapp", Tag: latestTag, Digest: "",
		},
		"ghcr.io/me/app:v1": {Registry: "ghcr.io", Repository: "me/app", Tag: "v1", Digest: ""},
		"localhost:5000/app": {
			Registry: "localhost:5000", Repository: "app", Tag: latestTag, Digest: "",
		},
		"registry.example.com:8443/team/app:2": {
			Registry: "registry.example.com:8443", Repository: "team/app", Tag: "2", Digest: "",
		},
		"ghcr.io/me/app@sha256:abc": {Registry: "ghcr.io", Repository: "me/app", Tag: "", Digest: "sha256:abc"},
		"nginx:1.27@sha256:abc": {
			Registry: imageref.DockerHubHost, Repository: nginxRepository, Tag: "1.27", Digest: "sha256:abc",
		},
	}

	for input, want := range cases {
		got, err := imageref.Parse(input)
		require.NoError(t, err, input)
		assert.Equal(t, want, got, input)
	}

	for _, input := range []string{"", "nginx:", "ghcr.io/", "a b", "nginx@nodigest"} {
		_, err := imageref.Parse(input)
		require.ErrorIs(t, err, imageref.ErrInvalid, input)
	}
}

func TestRendering(t *testing.T) {
	t.Parallel()

	ref, err := imageref.Parse("nginx:1.27")
	require.NoError(t, err)

	assert.Equal(t, "index.docker.io/library/nginx", ref.Name())
	assert.Equal(t, "index.docker.io/library/nginx:1.27", ref.Key())
	assert.Equal(t, "index.docker.io/library/nginx:1.27", ref.String())
	assert.Equal(t, "nginx:1.27", ref.Spec(), "Docker Hub official images are written without host and library/")
	assert.Equal(t, "nginx:1.28", ref.WithTag("1.28").Spec())

	ref, err = imageref.Parse("ghcr.io/me/app:v1")
	require.NoError(t, err)

	assert.Equal(t, "ghcr.io/me/app:v2", ref.WithTag("v2").Spec())
}

func TestNormalizeRegistry(t *testing.T) {
	t.Parallel()

	for input, want := range map[string]string{
		"":                             "index.docker.io",
		"https://registry-1.docker.io": imageref.DockerHubHost,
		"docker.io":                    "index.docker.io",
		"https://gcr.io/":              "gcr.io",
		"http://localhost:5000":        "localhost:5000",
	} {
		assert.Equal(t, want, imageref.NormalizeRegistry(input), input)
	}
}

func TestMatches(t *testing.T) {
	t.Parallel()

	nginx, err := imageref.Parse("nginx")
	require.NoError(t, err)

	app, err := imageref.Parse("ghcr.io/me/app:v1")
	require.NoError(t, err)

	assert.True(t, nginx.Matches(""))
	assert.True(t, nginx.Matches("nginx"))
	assert.True(t, nginx.Matches(nginxRepository))
	assert.True(t, nginx.Matches("Library/NGINX"))
	assert.False(t, nginx.Matches("nginx-exporter"))
	assert.False(t, nginx.Matches("me/nginx"))
	assert.True(t, app.Matches("me/app"))
	assert.True(t, app.Matches("ghcr.io/me/app"))
	assert.False(t, app.Matches("app"))
}

func TestReplaceTag(t *testing.T) {
	t.Parallel()

	for input, want := range map[string]string{
		"nginx":                       "nginx:2",
		"nginx:1":                     "nginx:2",
		"docker.io/library/nginx:1":   "docker.io/library/nginx:2",
		"localhost:5000/app":          "localhost:5000/app:2",
		"localhost:5000/app:1":        "localhost:5000/app:2",
		"ghcr.io/me/app:v1@sha256:ab": "ghcr.io/me/app:2",
	} {
		assert.Equal(t, want, imageref.ReplaceTag(input, "2"), input)
	}
}
