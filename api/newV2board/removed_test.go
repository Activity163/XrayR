package newV2board

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/XrayR-project/XrayR/api"
)

// removedStub answers every request with the given status, optionally adding the
// panel's "node state" header.
func removedStub(t *testing.T, status int, state string) *APIClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if state != "" {
			w.Header().Set(api.NodeStateHeader, state)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"status":"fail","message":"Server does not exist","data":null,"error":null}`))
	}))
	t.Cleanup(server.Close)
	client := New(&api.Config{APIHost: server.URL, Key: "token", NodeID: 9, NodeType: "Vless", Timeout: 2})
	client.Client.SetRetryCount(0)
	return client
}

func TestDeletedNodeIsReportedAsErrNodeRemoved(t *testing.T) {
	client := removedStub(t, http.StatusNotFound, api.NodeStateAbsent)
	client.eTags["node"] = `"stale-node"`
	client.eTags["users"] = `"stale-users"`

	_, err := client.GetNodeInfo()
	if !errors.Is(err, api.ErrNodeRemoved) {
		t.Fatalf("GetNodeInfo: want ErrNodeRemoved, got %v", err)
	}
	if len(client.eTags) != 0 {
		t.Fatalf("ETags must be forgotten once the node is gone, got %v", client.eTags)
	}

	client.eTags["users"] = `"stale-users"`
	_, err = client.GetUserList()
	if !errors.Is(err, api.ErrNodeRemoved) {
		t.Fatalf("GetUserList: want ErrNodeRemoved, got %v", err)
	}
	if len(client.eTags) != 0 {
		t.Fatalf("ETags must be forgotten once the node is gone, got %v", client.eTags)
	}
}

// TestPlainNotFoundKeepsTheNodeOnItsSnapshot guards the boundary: only the full
// 404 + header signal means "deleted". A bare 404 (proxy, wrong path, a panel
// build without the route) must not tear the node down.
func TestPlainNotFoundKeepsTheNodeOnItsSnapshot(t *testing.T) {
	client := removedStub(t, http.StatusNotFound, "")
	client.eTags["node"] = `"kept"`

	_, err := client.GetNodeInfo()

	if err == nil {
		t.Fatal("want an error")
	}
	if errors.Is(err, api.ErrNodeRemoved) {
		t.Fatalf("a plain 404 must not be treated as a deleted node: %v", err)
	}
	if errors.Is(err, api.ErrNodeDisabled) {
		t.Fatalf("a plain 404 must not be treated as a disabled node: %v", err)
	}
	if client.eTags["node"] != `"kept"` {
		t.Fatal("ETags must survive an ordinary panel error")
	}
}
