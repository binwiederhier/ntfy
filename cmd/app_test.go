package cmd

import (
	"bytes"
	"encoding/json"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	"heckel.io/ntfy/v2/client"
	"heckel.io/ntfy/v2/log"
	"os"
	"strings"
	"testing"
)

// This only contains helpers so far

func TestMain(m *testing.M) {
	log.SetLevel(log.ErrorLevel)
	os.Exit(m.Run())
}

func newTestApp() (*cli.App, *bytes.Buffer, *bytes.Buffer, *bytes.Buffer) {
	var stdin, stdout, stderr bytes.Buffer
	app := New()
	app.Reader = &stdin
	app.Writer = &stdout
	app.ErrWriter = &stderr
	return app, &stdin, &stdout, &stderr
}

func toMessage(t *testing.T, s string) *client.Message {
	var m *client.Message
	if err := json.NewDecoder(strings.NewReader(s)).Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestApplyLogLevelOverrides(t *testing.T) {
	t.Cleanup(func() {
		log.ResetLevelOverrides()
		log.SetLevel(log.ErrorLevel)
	})
	log.SetLevel(log.InfoLevel)

	require.Nil(t, applyLogLevelOverrides([]string{
		"tag=manager -> trace",
		"user_agent=Mozilla/5.0 (X11; Linux x86_64) -> debug",
		"visitor_ip = 1.2.3.4   ->   DEBUG",
		"time_taken_ms -> debug",
	}))

	require.True(t, log.Field("tag", "manager").Loggable(log.TraceLevel))
	require.False(t, log.Field("tag", "other").Loggable(log.DebugLevel))
	require.True(t, log.Field("user_agent", "Mozilla/5.0 (X11; Linux x86_64)").Loggable(log.DebugLevel))
	require.False(t, log.Field("user_agent", "Mozilla/5.0").Loggable(log.DebugLevel))
	require.True(t, log.Field("visitor_ip", "1.2.3.4").Loggable(log.DebugLevel))
	require.True(t, log.Field("time_taken_ms", 12).Loggable(log.DebugLevel))
}

func TestApplyLogLevelOverrides_Invalid(t *testing.T) {
	t.Cleanup(log.ResetLevelOverrides)
	for _, override := range []string{
		"",
		"tag=manager",
		"tag=manager -> verbose",
		"tag= -> debug",
		"tag with spaces=manager -> debug",
	} {
		require.Error(t, applyLogLevelOverrides([]string{override}), override)
	}
}
