package scrub

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestURLRemovesQueryAndUserInfo(t *testing.T) {
	assert.Equal(t, "https://panel.example.com/api",
		URL("https://user:pass@panel.example.com/api?token=secret&node=1"))
	assert.Equal(t, "/api", URL("/api?token=secret"))
	assert.Equal(t, "https://panel.example.com/api", URL("https://panel.example.com/api"))
}

func TestTextScrubsURLInsideALogLine(t *testing.T) {
	line := `WARN RESTY Get "https://xboard.example.com/api/v1/server/UniProxy/config?node_id=9&node_type=vless&token=5ad6d8c8deadbeef": read tcp: connection reset by peer, Attempt 1`

	got := Text(line)

	assert.NotContains(t, got, "5ad6d8c8deadbeef")
	assert.NotContains(t, got, "token=")
	assert.Contains(t, got, "https://xboard.example.com/api/v1/server/UniProxy/config")
	assert.Contains(t, got, "connection reset by peer")
}

func TestTextScrubsBareCredentials(t *testing.T) {
	for _, line := range []string{
		"panel rejected ApiKey=supersecretvalue",
		`config: {"token": "abc123"}`,
		"Authorization: Bearer abc.def.ghi",
	} {
		got := Text(line)
		assert.Contains(t, got, Mask, line)
		assert.NotContains(t, got, "supersecretvalue")
		assert.NotContains(t, got, "abc123")
		assert.NotContains(t, got, "abc.def.ghi")
	}
}

func TestTextLeavesOrdinaryProseAlone(t *testing.T) {
	const prose = "node 9 accepted 12 users; upstream is reachable"

	assert.Equal(t, prose, Text(prose))
	assert.Equal(t, "", Text(""))
}
