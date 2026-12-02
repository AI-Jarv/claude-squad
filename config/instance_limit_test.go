package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetInstanceLimit(t *testing.T) {
	assert.Equal(t, 10, DefaultInstanceLimit, "upstream's limit is 10")
	assert.Equal(t, 10, (*Config)(nil).GetInstanceLimit())
	assert.Equal(t, 10, (&Config{}).GetInstanceLimit(), "not set")
	assert.Equal(t, 10, (&Config{InstanceLimit: -3}).GetInstanceLimit(), "a negative value is not a limit")
	assert.Equal(t, 10, DefaultConfig().GetInstanceLimit())
	assert.Equal(t, 1, (&Config{InstanceLimit: 1}).GetInstanceLimit())
	assert.Equal(t, 50, (&Config{InstanceLimit: 50}).GetInstanceLimit())
}

func loadConfigWith(t *testing.T, content string) *Config {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".claude-squad")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(content), 0o644))
	t.Setenv("HOME", home)
	return LoadConfig()
}

func TestInstanceLimitFromConfigFile(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		cfg := loadConfigWith(t, `{"default_program": "claude", "instance_limit": 40}`)
		assert.Equal(t, 40, cfg.GetInstanceLimit())
	})
	t.Run("an existing file without the key keeps the default", func(t *testing.T) {
		cfg := loadConfigWith(t, `{"default_program": "claude", "branch_prefix": "x/"}`)
		assert.Equal(t, 10, cfg.GetInstanceLimit())
	})
	t.Run("zero or negative keeps the default", func(t *testing.T) {
		assert.Equal(t, 10, loadConfigWith(t, `{"instance_limit": 0}`).GetInstanceLimit())
		assert.Equal(t, 10, loadConfigWith(t, `{"instance_limit": -5}`).GetInstanceLimit())
	})
}

// A default config does not write the key: upstream's files stay as they are.
func TestInstanceLimitIsNotWrittenUnlessSet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	require.NoError(t, SaveConfig(DefaultConfig()))
	data, err := os.ReadFile(filepath.Join(home, ".claude-squad", ConfigFileName))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "instance_limit")

	cfg := DefaultConfig()
	cfg.InstanceLimit = 30
	require.NoError(t, SaveConfig(cfg))
	data, err = os.ReadFile(filepath.Join(home, ".claude-squad", ConfigFileName))
	require.NoError(t, err)
	assert.Contains(t, string(data), `"instance_limit": 30`)
}
