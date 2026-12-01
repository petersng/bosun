package task

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LaunchEnvVar names the file holding the launching invocation's environment,
// since agent-exec otherwise inherits the tmux server's stale one.
const LaunchEnvVar = "BOSUN_LAUNCH_ENV"

// launchEnvPrefix names the handoff files.
const launchEnvPrefix = ".launch-env-"

// writeLaunchEnv writes environ NUL-separated to a new 0600 file in dir and
// returns its path.
func writeLaunchEnv(dir string, environ []string) (string, error) {
	f, err := os.CreateTemp(dir, launchEnvPrefix+"*")
	if err != nil {
		return "", fmt.Errorf("handing the environment to the agent: %w", err)
	}
	_, werr := f.WriteString(strings.Join(environ, "\x00"))
	if err := errors.Join(werr, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("handing the environment to the agent: %w", err)
	}
	return f.Name(), nil
}

// clearLaunchEnv deletes every handoff file left in dir, since each holds
// secrets an agent never consumed.
func clearLaunchEnv(dir string) {
	matches, err := filepath.Glob(filepath.Join(dir, launchEnvPrefix+"*"))
	if err != nil {
		return
	}
	for _, path := range matches {
		_ = os.Remove(path)
	}
}

// ConsumeLaunchEnv reads and deletes the file writeLaunchEnv wrote, so its
// secrets rest on disk only until the agent starts.
func ConsumeLaunchEnv(path string) ([]string, error) {
	if path == "" {
		return nil, fmt.Errorf("%s is not set", LaunchEnvVar)
	}
	data, err := os.ReadFile(path)
	_ = os.Remove(path) // deleted even on a read failure, since it holds secrets
	if err != nil {
		return nil, err
	}
	var environ []string
	for _, kv := range strings.Split(string(data), "\x00") {
		if kv != "" {
			environ = append(environ, kv)
		}
	}
	return environ, nil
}
