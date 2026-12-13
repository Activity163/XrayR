package api_test

import (
	"bytes"
	"io"
	"os"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/XrayR-project/XrayR/api"
)

// captureLogs redirects the global logrus logger into a buffer for the duration
// of the test. The panel adapters log through that logger, so this is the only
// way to assert on what actually reaches journald.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	buffer := &bytes.Buffer{}
	previousOut := log.StandardLogger().Out
	previousFormatter := log.StandardLogger().Formatter
	previousLevel := log.GetLevel()
	log.SetOutput(buffer)
	log.SetFormatter(&log.TextFormatter{DisableTimestamp: true, DisableColors: true})
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() {
		log.SetOutput(previousOut)
		log.SetFormatter(previousFormatter)
		log.SetLevel(previousLevel)
	})
	return buffer
}

// stderrCapture collects everything the process writes to stderr, which is what
// journald records for the service. resty's own default logger keeps a private
// standard-library logger on the original os.Stderr, so swapping the package
// variable does not silence it — but every logger this adapter installs does go
// through logrus, and logrus writes here too.
type stderrCapture struct {
	previous *os.File
	write    *os.File
	read     *os.File
	done     chan string
	output   string
	stopped  bool
}

func captureStderr(t *testing.T) *stderrCapture {
	t.Helper()
	readEnd, writeEnd, err := os.Pipe()
	require.NoError(t, err)
	capture := &stderrCapture{
		previous: os.Stderr,
		write:    writeEnd,
		read:     readEnd,
		done:     make(chan string, 1),
	}
	os.Stderr = writeEnd
	log.SetOutput(writeEnd)
	go func() {
		data, _ := io.ReadAll(readEnd)
		capture.done <- string(data)
	}()
	t.Cleanup(func() { capture.stop() })
	return capture
}

func (c *stderrCapture) stop() string {
	if c.stopped {
		return c.output
	}
	c.stopped = true
	os.Stderr = c.previous
	log.SetOutput(c.previous)
	_ = c.write.Close()
	c.output = <-c.done
	_ = c.read.Close()
	return c.output
}

func TestPanelLoggerRedactsCredentials(t *testing.T) {
	buffer := captureLogs(t)

	api.PanelLogger().Warnf(`Get %q: %s, Attempt %d`,
		"https://panel.example.com/api/v1/server/UniProxy/config?node_id=9&node_type=vless&token=5ad6d8c8deadbeefcaf4a9",
		"read tcp: connection reset by peer", 1)

	output := buffer.String()
	assert.Contains(t, output, "RESTY")
	assert.Contains(t, output, "panel.example.com/api/v1/server/UniProxy/config")
	assert.NotContains(t, output, "5ad6d8c8deadbeefcaf4a9", "the panel token must never be logged")
	assert.NotContains(t, output, "token=", "the query string must be dropped, not merely shortened")
}

// TestHTTPClientRetryLogDoesNotLeakToken reproduces the production leak: the
// adapter authenticates with a query parameter and resty logs the full URL when
// it retries. The journal on the node showed these lines verbatim on 2026-11-30
// and 2026-12-01, e.g.
//
//	WARN RESTY Get "https://…/UniProxy/config?node_id=9&node_type=vless&token=…": …, Attempt 1
func TestHTTPClientRetryLogDoesNotLeakToken(t *testing.T) {
	buffer := captureLogs(t)

	client := api.NewHTTPClient(&api.Config{APIHost: "http://127.0.0.1:1", Timeout: 1})
	client.SetRetryCount(1)
	client.SetRetryWaitTime(2 * time.Millisecond)

	_, err := client.R().
		SetQueryParams(map[string]string{"node_id": "9", "node_type": "vless", "token": "5ad6d8c8deadbeefcaf4a9"}).
		Get("/api/v1/server/UniProxy/config")
	require.Error(t, err)

	output := buffer.String()
	require.NotEmpty(t, output, "resty must still report the failing attempt")
	assert.Contains(t, output, "RESTY")
	assert.NotContains(t, output, "5ad6d8c8deadbeefcaf4a9")
	assert.NotContains(t, output, "token=")
}

// TestNoTokenReachesStderr is the end-to-end guard: whatever the adapter logs
// during a failing, retried panel request, journald must not receive the token.
func TestNoTokenReachesStderr(t *testing.T) {
	capture := captureStderr(t)

	client := api.NewHTTPClient(&api.Config{APIHost: "http://127.0.0.1:1", Timeout: 1})
	client.SetRetryCount(2)
	client.SetRetryWaitTime(2 * time.Millisecond)
	_, err := client.R().
		SetQueryParams(map[string]string{"node_id": "9", "token": "5ad6d8c8deadbeefcaf4a9"}).
		Post("/api/v1/server/UniProxy/status")
	require.Error(t, err)

	output := capture.stop()
	require.NotEmpty(t, output, "the failing attempt is still reported")
	assert.NotContains(t, output, "5ad6d8c8deadbeefcaf4a9")
	assert.NotContains(t, output, "token=")
	assert.Contains(t, output, "127.0.0.1:1", "the target stays visible for operators")
}
