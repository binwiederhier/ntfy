//go:build (darwin || linux || dragonfly || freebsd || netbsd || openbsd) && !noserver

package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/log"
)

func TestReloadLogLevel_FailedReloadKeepsActiveOverrides(t *testing.T) {
	// A SIGHUP reload that hits a malformed log-level-overrides entry must leave the
	// overrides that are running untouched, instead of wiping them and installing the
	// valid entries that came before the bad one.
	t.Cleanup(func() {
		log.ResetLevelOverrides()
		log.SetLevel(log.ErrorLevel)
	})
	var out bytes.Buffer
	log.SetOutput(&out)
	log.SetFormat(log.TextFormat)
	log.SetLevel(log.InfoLevel)
	log.ResetLevelOverrides()
	log.SetLevelOverride("tag", "kept", log.DebugLevel)

	configFile := filepath.Join(t.TempDir(), "server.yml")
	content := "listen-http: \"127.0.0.1:18911\"\nlog-level-overrides:\n  - \"tag=partial -> DEBUG\"\n  - \"malformed\"\n"
	require.Nil(t, os.WriteFile(configFile, []byte(content), 0600))
	source, err := newYamlSourceFromFile(configFile, flagsServe)
	require.Nil(t, err)

	err = reloadLogLevel(source)
	require.NotNil(t, err)

	out.Reset()
	log.Tag("kept").Debug("previous override still in place")
	log.Tag("partial").Debug("rejected override must not be applied")
	require.Contains(t, out.String(), "previous override still in place")
	require.NotContains(t, out.String(), "rejected override must not be applied")
}

func TestReloadLogLevel_KeepsLevelWhenConfigHasNoLogLevel(t *testing.T) {
	// A config file without log-level must not overwrite the level that was set on the
	// command line (--log-level=debug) or in NTFY_LOG_LEVEL.
	t.Cleanup(func() {
		log.ResetLevelOverrides()
		log.SetLevel(log.ErrorLevel)
	})
	var out bytes.Buffer
	log.SetOutput(&out)
	log.SetFormat(log.TextFormat)
	log.SetLevel(log.DebugLevel)
	log.ResetLevelOverrides()

	configFile := filepath.Join(t.TempDir(), "server.yml")
	content := "listen-http: \"127.0.0.1:18921\"\n"
	require.Nil(t, os.WriteFile(configFile, []byte(content), 0600))
	source, err := newYamlSourceFromFile(configFile, flagsServe)
	require.Nil(t, err)

	require.Nil(t, reloadLogLevel(source))

	require.Equal(t, log.DebugLevel, log.CurrentLevel())
	require.Contains(t, out.String(), "Log level is DEBUG")
}
