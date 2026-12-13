package newV2board

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/XrayR-project/XrayR/api"
)

// captureRequest runs one request against a stub panel and returns the request
// it received, so a test can assert on what actually left the node.
func captureRequest(t *testing.T, config *api.Config) *http.Request {
	t.Helper()
	received := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Clone(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"server_port":443,"network":"tcp","tls":0,"users":[]}`))
	}))
	t.Cleanup(server.Close)

	config.APIHost = server.URL
	if config.Timeout == 0 {
		config.Timeout = 2
	}
	client := New(config)
	client.Client.SetRetryCount(0)

	if _, err := client.GetNodeInfo(); err != nil {
		t.Fatalf("GetNodeInfo: %v", err)
	}
	select {
	case request := <-received:
		return request
	default:
		t.Fatal("the panel stub received no request")
		return nil
	}
}

func TestTokenTravelsInTheHeaderWhenEnabled(t *testing.T) {
	request := captureRequest(t, &api.Config{
		Key: "node-secret-token", NodeID: 9, NodeType: "Vless", TokenInHeader: true,
	})

	if got := request.Header.Get(api.NodeTokenHeader); got != "node-secret-token" {
		t.Fatalf("%s = %q, want the configured key", api.NodeTokenHeader, got)
	}
	if got := request.URL.Query().Get("token"); got != "" {
		t.Fatalf("token must not travel in the URL, got %q", got)
	}
	// The non-secret routing parameters stay in the query string.
	if got := request.URL.Query().Get("node_id"); got != "9" {
		t.Fatalf("node_id = %q, want 9", got)
	}
	if got := request.URL.Query().Get("node_type"); got != "vless" {
		t.Fatalf("node_type = %q, want vless", got)
	}
}

// TestTokenStaysInTheQueryForLegacyPanels documents the compatibility mode: a
// panel that predates the header support only reads the query parameter, so the
// node has to keep sending it there. Enabling TokenInHeader requires the panel
// to accept the header first.
func TestTokenStaysInTheQueryForLegacyPanels(t *testing.T) {
	request := captureRequest(t, &api.Config{
		Key: "node-secret-token", NodeID: 9, NodeType: "Vless",
	})

	if got := request.URL.Query().Get("token"); got != "node-secret-token" {
		t.Fatalf("token = %q, want the configured key", got)
	}
	if got := request.Header.Get(api.NodeTokenHeader); got != "" {
		t.Fatalf("%s must not be sent when the header mode is off, got %q", api.NodeTokenHeader, got)
	}
}
