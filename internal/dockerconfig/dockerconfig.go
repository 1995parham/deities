// Package dockerconfig reads the credentials stored in a Docker config file
// (the ".dockerconfigjson" of a kubernetes.io/dockerconfigjson pull secret),
// so that Deities can authenticate to a registry with the same secret the
// kubelet uses to pull from it.
package dockerconfig

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/1995parham/deities/internal/imageref"
)

// Credentials are a username and password for one registry.
type Credentials struct {
	Username string
	Password string
}

type entry struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Auth     string `json:"auth"`
}

// Find returns the credentials stored for registryHost. Keys in the file may
// be written as a bare host, with a scheme, or with a path ("https://index.docker.io/v1/"),
// and all Docker Hub spellings are treated as one. An empty or missing config is
// not an error: it just has no credentials.
func Find(data []byte, registryHost string) (Credentials, bool, error) {
	if len(data) == 0 {
		return Credentials{}, false, nil
	}

	var config struct {
		Auths map[string]entry `json:"auths"`
	}

	if err := json.Unmarshal(data, &config); err != nil {
		return Credentials{}, false, fmt.Errorf("invalid docker config: %w", err)
	}

	want := imageref.NormalizeRegistry(registryHost)

	for key, value := range config.Auths {
		if hostOf(key) != want {
			continue
		}

		creds, err := value.credentials()
		if err != nil {
			return Credentials{}, false, fmt.Errorf("entry for %q: %w", key, err)
		}

		return creds, true, nil
	}

	return Credentials{}, false, nil
}

func hostOf(key string) string {
	host := imageref.NormalizeRegistry(key)
	host, _, _ = strings.Cut(host, "/")

	return imageref.NormalizeRegistry(host)
}

func (e entry) credentials() (Credentials, error) {
	if e.Username != "" {
		return Credentials{Username: e.Username, Password: e.Password}, nil
	}

	if e.Auth == "" {
		return Credentials{}, nil
	}

	decoded, err := base64.StdEncoding.DecodeString(e.Auth)
	if err != nil {
		return Credentials{}, fmt.Errorf("auth is not base64: %w", err)
	}

	username, password, found := strings.Cut(string(decoded), ":")
	if !found {
		return Credentials{}, fmt.Errorf("auth is not \"username:password\"") //nolint:err113
	}

	return Credentials{Username: username, Password: password}, nil
}
