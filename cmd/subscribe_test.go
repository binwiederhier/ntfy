package cmd

import (
	"fmt"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCLI_Subscribe_Default_UserPass_Subscription_Token(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-user: philipp
default-password: mypass
subscribe:
  - topic: mytopic
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Token_Subscription_UserPass(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Basic cGhpbGlwcDpteXBhc3M=", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
subscribe:
  - topic: mytopic
    user: philipp
    password: mypass
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Token_Subscription_Token(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_FAKETOKEN01234567890FAKETOKEN
subscribe:
  - topic: mytopic
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_UserPass_Subscription_UserPass(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Basic cGhpbGlwcDpteXBhc3M=", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-user: fake
default-password: password
subscribe:
  - topic: mytopic
    user: philipp
    password: mypass
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Token_Subscription_Empty(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
subscribe:
  - topic: mytopic
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_UserPass_Subscription_Empty(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Basic cGhpbGlwcDpteXBhc3M=", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-user: philipp
default-password: mypass
subscribe:
  - topic: mytopic
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Empty_Subscription_Token(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
subscribe:
  - topic: mytopic
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Empty_Subscription_UserPass(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Basic cGhpbGlwcDpteXBhc3M=", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
subscribe:
  - topic: mytopic
    user: philipp
    password: mypass
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Token_CLI_Token(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_FAKETOKEN0123456789FAKETOKEN
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename, "--token", "tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", "mytopic"}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Token_CLI_UserPass(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Basic cGhpbGlwcDpteXBhc3M=", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename, "--user", "philipp:mypass", "mytopic"}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_Token_Subscription_Token_CLI_UserPass(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_FAKETOKEN01234567890FAKETOKEN
subscribe:
  - topic: mytopic
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename, "--user", "philipp:mypass"}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Token_And_UserPass(t *testing.T) {
	app, _, _, _ := newTestApp()
	err := app.Run([]string{"ntfy", "subscribe", "--poll", "--token", "tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", "--user", "philipp:mypass", "mytopic", "triggered"})
	require.Error(t, err)
	require.Equal(t, "cannot set both --user and --token", err.Error())
}

func TestCLI_Subscribe_Default_Token(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename, "mytopic"}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Default_UserPass(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "Basic cGhpbGlwcDpteXBhc3M=", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-user: philipp
default-password: mypass
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename, "mytopic"}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Override_Default_UserPass_With_Empty_UserPass(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-user: philipp
default-password: mypass
subscribe:
  - topic: mytopic
    user: ""
    password: ""
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_Override_Default_Token_With_Empty_Token(t *testing.T) {
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)
		require.Equal(t, "", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
default-token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
subscribe:
  - topic: mytopic
    token: ""
`, server.URL)), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

// resetEnvFlags clears env-backed flag values after a test: urfave/cli writes them into
// the shared flag objects, so they would otherwise leak into later tests
func resetEnvFlags(t *testing.T) {
	t.Cleanup(func() {
		for _, flags := range [][]cli.Flag{flagsPublish, flagsSubscribe} {
			for _, f := range flags {
				if s, ok := f.(*cli.StringFlag); ok && (s.Name == "config" || s.Name == "default-host") {
					s.Value = ""
				}
			}
		}
	})
}

func TestCLI_Subscribe_DefaultHost_Flag(t *testing.T) {
	resetEnvFlags(t)
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	// Config and environment point to a dead host; --default-host must override both
	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(`
default-host: http://127.0.0.1:1
`), 0600))
	t.Setenv("NTFY_DEFAULT_HOST", "http://127.0.0.1:1")

	app, _, stdout, _ := newTestApp()
	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--config=" + filename, "--default-host=" + server.URL, "mytopic"}))
	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_DefaultHost_Env(t *testing.T) {
	resetEnvFlags(t)
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	// Config points to a dead host; NTFY_DEFAULT_HOST must override it
	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(`
default-host: http://127.0.0.1:1
`), 0600))
	t.Setenv("NTFY_DEFAULT_HOST", server.URL)

	app, _, stdout, _ := newTestApp()
	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--config=" + filename, "mytopic"}))
	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

func TestCLI_Subscribe_ConfigEnvVar(t *testing.T) {
	resetEnvFlags(t)
	message := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"mytopic","message":"triggered"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/mytopic/json", r.URL.Path)

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(message))
	}))
	defer server.Close()

	filename := filepath.Join(t.TempDir(), "client.yml")
	require.Nil(t, os.WriteFile(filename, []byte(fmt.Sprintf(`
default-host: %s
`, server.URL)), 0600))

	// NTFY_CONFIG must be honored by subscribe, like it is by publish (#1483).
	// urfave/cli v2 caches env-sourced flag values on shared flag instances, so the
	// env var under test must be the only new one: clear NTFY_DEFAULT_HOST first.
	t.Setenv("NTFY_DEFAULT_HOST", "")
	t.Setenv("NTFY_CONFIG", filename)

	app, _, stdout, _ := newTestApp()
	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "mytopic"}))
	require.Equal(t, message, strings.TrimSpace(stdout.String()))
}

// requestRecorder records what each test server was sent, so that assertions run on the test
// goroutine and not inside a handler.
type requestRecorder struct {
	mu          sync.Mutex
	authValues  []string
	queryValues []string
}

func (r *requestRecorder) record(auth, query string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.authValues = append(r.authValues, auth)
	r.queryValues = append(r.queryValues, query)
}

func (r *requestRecorder) headers() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.authValues...)
}

func (r *requestRecorder) queries() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.queryValues...)
}

func newRecordingPollServer(t *testing.T, message string) (*httptest.Server, *requestRecorder) {
	t.Helper()
	recorder := &requestRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.record(r.Header.Get("Authorization"), r.URL.RawQuery)
		w.Write([]byte(message))
	}))
	t.Cleanup(server.Close)
	return server, recorder
}

// TestCLI_Subscribe_Poll_FromConfig_Auth pins that each polled subscription is sent only its own
// credentials (GHSA-8cfh-8jc6-w47r), and that the default and explicitly-empty cases still work.
// FIRST and SECOND in the config stand for the two test servers.
func TestCLI_Subscribe_Poll_FromConfig_Auth(t *testing.T) {
	tests := []struct {
		name       string
		config     string
		cliTopic   bool
		wantFirst  string
		wantSecond string
	}{
		{
			name: "subscription token is not sent to the next subscription",
			config: `
subscribe:
  - topic: FIRST/private
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
  - topic: SECOND/public
`,
			wantFirst:  "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2",
			wantSecond: "",
		},
		{
			name: "subscription basic auth is not sent to the next subscription",
			config: `
subscribe:
  - topic: FIRST/private
    user: philipp
    password: mypass
  - topic: SECOND/public
`,
			wantFirst:  "Basic cGhpbGlwcDpteXBhc3M=",
			wantSecond: "",
		},
		{
			name: "subscription token is not sent to the command line topic",
			config: `
subscribe:
  - topic: FIRST/private
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
`,
			cliTopic:   true,
			wantFirst:  "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2",
			wantSecond: "",
		},
		{
			name: "subscription without auth falls back to the default token",
			config: `
default-token: tk_default29RhuMzNIz2AgQdq7mVBoFD
subscribe:
  - topic: FIRST/private
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
  - topic: SECOND/other
`,
			wantFirst:  "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2",
			wantSecond: "Bearer tk_default29RhuMzNIz2AgQdq7mVBoFD",
		},
		{
			name: "explicitly empty subscription token clears auth",
			config: `
default-token: tk_default29RhuMzNIz2AgQdq7mVBoFD
subscribe:
  - topic: FIRST/private
    token: tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2
  - topic: SECOND/public
    token: ""
`,
			wantFirst:  "Bearer tk_AgQdq7mVBoFD37zQVN29RhuMzNIz2",
			wantSecond: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			firstMessage := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"private","message":"first"}`
			secondMessage := `{"id":"aBcDeFgHiJkL","time":125,"expires":1125,"event":"message","topic":"public","message":"second"}`
			first, firstAuth := newRecordingPollServer(t, firstMessage)
			second, secondAuth := newRecordingPollServer(t, secondMessage)

			filename := filepath.Join(t.TempDir(), "client.yml")
			config := strings.NewReplacer("FIRST", first.URL, "SECOND", second.URL).Replace(tc.config)
			require.Nil(t, os.WriteFile(filename, []byte(config), 0600))

			args := []string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}
			if tc.cliTopic {
				args = append(args, second.URL+"/public")
			}
			app, _, stdout, _ := newTestApp()

			require.Nil(t, app.Run(args))

			require.Equal(t, []string{tc.wantFirst}, firstAuth.headers())
			require.Equal(t, []string{tc.wantSecond}, secondAuth.headers())
			require.Contains(t, stdout.String(), firstMessage)
			require.Contains(t, stdout.String(), secondMessage)
		})
	}
}

// TestCLI_Subscribe_Poll_FromConfig_FiltersAndDefaultCommand pins that --poll honors a
// subscription's if: filters and falls back to default-command, as the streaming path does.
func TestCLI_Subscribe_Poll_FromConfig_FiltersAndDefaultCommand(t *testing.T) {
	filteredMessage := `{"id":"RXIQBFaieLVr","time":124,"expires":1124,"event":"message","topic":"filtered","message":"filtered"}`
	plainMessage := `{"id":"aBcDeFgHiJkL","time":125,"expires":1125,"event":"message","topic":"plain","message":"plain"}`
	filtered, filteredRecorder := newRecordingPollServer(t, filteredMessage)
	plain, plainRecorder := newRecordingPollServer(t, plainMessage)

	filename := filepath.Join(t.TempDir(), "client.yml")
	config := strings.NewReplacer("FIRST", filtered.URL, "SECOND", plain.URL).Replace(`
default-command: 'echo ran-default-command'
subscribe:
  - topic: FIRST/filtered
    if:
        priority: high,urgent
  - topic: SECOND/plain
    command: 'echo ran-subscription-command'
`)
	require.Nil(t, os.WriteFile(filename, []byte(config), 0600))

	app, _, stdout, _ := newTestApp()

	require.Nil(t, app.Run([]string{"ntfy", "subscribe", "--poll", "--from-config", "--config=" + filename}))

	require.Equal(t, []string{"poll=1&priority=high%2Curgent"}, filteredRecorder.queries())
	require.Equal(t, []string{"poll=1"}, plainRecorder.queries(), "a subscription without if: must not be sent a filter")
	require.Contains(t, stdout.String(), "ran-default-command", "a subscription without a command must fall back to default-command")
	require.Contains(t, stdout.String(), "ran-subscription-command", "a subscription's own command must override default-command")
	require.NotContains(t, stdout.String(), filteredMessage, "a command replaces the raw JSON print")
}
