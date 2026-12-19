package dockerconfig_test

import (
	"encoding/base64"
	"testing"

	"github.com/1995parham/deities/internal/dockerconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFind(t *testing.T) {
	t.Parallel()

	auth := base64.StdEncoding.EncodeToString([]byte("bob:p:ass"))
	data := []byte(`{"auths":{
		"https://index.docker.io/v1/": {"username":"hubuser","password":"hubpass"},
		"ghcr.io": {"auth":"` + auth + `"},
		"registry.example.com:8443": {"username":"u","password":"p"}
	}}`)

	creds, found, err := dockerconfig.Find(data, "ghcr.io")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, dockerconfig.Credentials{Username: "bob", Password: "p:ass"}, creds, "password may contain colons")

	for _, host := range []string{"index.docker.io", "docker.io", "registry-1.docker.io", ""} {
		creds, found, err = dockerconfig.Find(data, host)
		require.NoError(t, err, host)
		assert.True(t, found, host)
		assert.Equal(t, "hubuser", creds.Username, host)
	}

	creds, found, err = dockerconfig.Find(data, "registry.example.com:8443")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "u", creds.Username)

	_, found, err = dockerconfig.Find(data, "gcr.io")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestFindEdgeCases(t *testing.T) {
	t.Parallel()

	_, found, err := dockerconfig.Find(nil, "ghcr.io")
	require.NoError(t, err)
	assert.False(t, found)

	_, _, err = dockerconfig.Find([]byte("{nope"), "ghcr.io")
	require.Error(t, err)

	_, _, err = dockerconfig.Find([]byte(`{"auths":{"ghcr.io":{"auth":"!!!"}}}`), "ghcr.io")
	require.Error(t, err)

	_, _, err = dockerconfig.Find(
		[]byte(`{"auths":{"ghcr.io":{"auth":"`+base64.StdEncoding.EncodeToString([]byte("nocolon"))+`"}}}`), "ghcr.io")
	require.Error(t, err)
}
