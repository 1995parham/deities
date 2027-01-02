package config_test

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/1995parham/deities/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//nolint:paralleltest
func TestConfigLoadingOrder(t *testing.T) {
	// Create a temporary directory for the test config file
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.toml")

	// Write a test config file with specific values
	configContent := `[logger]
level = "debug"

[controller]
check_interval = "10m"
`

	require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0o600))

	// Change to the temp directory so the config loader can find config.toml
	originalDir, err := os.Getwd()
	require.NoError(t, err)

	defer func() {
		t.Chdir(originalDir)
	}()

	t.Chdir(tempDir)

	// Set up environment variables (these should have highest priority)
	envVars := map[string]string{
		"deities_logger__level":              "warn",
		"deities_controller__check_interval": "15m",
		// Setting array items via environment variables is not supported.
		// Arrays must be defined in config.toml.
		// "deities_controller__deployments__0__namespace": "test",
		// "deities_controller__deployments__0__name":      "test",
	}

	for key, value := range envVars {
		t.Setenv(key, value)
	}

	cfg, err := config.Provide()
	require.NoError(t, err)

	// Verify environment variables override file values
	assert.Equal(t, "warn", cfg.Logger.Level)
	assert.Equal(t, 15*time.Minute, cfg.Controller.CheckInterval)
}

// The configuration is logged at startup, and the log is read by more people
// than the configuration is.
//
//nolint:paralleltest // changes the working directory and the default logger.
func TestSecretsAreNotLogged(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("deities_server__webhook_token", "hook-secret")

	require.NoError(t, os.WriteFile("config.toml", []byte(`
[[controller.registries]]
name = "https://gcr.io"
[controller.registries.auth]
username = "robot"
password = "registry-secret"

[[controller.registries]]
name = "https://ghcr.io"
[controller.registries.auth]
username = "robot"
password = "${GHCR_PASSWORD}"

[[notify.channels]]
type = "slack"
url = "https://hooks.slack.test/url-secret"

[[notify.channels]]
type = "telegram"
token = "telegram-secret"
chat_id = "1"
`), 0o600))

	var output bytes.Buffer

	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	cfg, err := config.Provide()
	require.NoError(t, err)

	assert.NotContains(t, output.String(), "-secret")
	assert.Contains(t, output.String(), "${GHCR_PASSWORD}")

	// Only the log is masked, not what Deities works with.
	assert.Equal(t, "hook-secret", cfg.Server.WebhookToken)
	assert.Equal(t, "registry-secret", cfg.Controller.Registries[0].Auth.Password)
	assert.Equal(t, "https://hooks.slack.test/url-secret", cfg.Notify.Channels[0].URL)
	assert.Equal(t, "telegram-secret", cfg.Notify.Channels[1].Token)
}
