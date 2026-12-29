//go:build integration

package panel_test

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/XrayR-project/XrayR/api"
	"github.com/XrayR-project/XrayR/config"
	"github.com/XrayR-project/XrayR/internal/snapshot"
	"github.com/XrayR-project/XrayR/panel"
	"github.com/XrayR-project/XrayR/service/controller"
)

// TestXboardNodeLifecycle runs a real Xray-core instance against a mock Xboard
// exposing the exact disabled/absent contract. It is integration-tagged because
// it opens a local listening socket and waits for real periodic ticks.
func TestXboardNodeLifecycle(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	cacheDir := t.TempDir()

	var mu sync.Mutex
	mode := "disabled"
	userCount := 1
	reported := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		currentMode := mode
		currentUserCount := userCount
		mu.Unlock()
		if r.Header.Get("X-Node-Token") != "lifecycle-secret" || r.URL.Query().Get("token") != "" {
			t.Errorf("request used incorrect token placement: path=%s", r.URL.Path)
		}
		if r.URL.Query().Get("node_id") != "1" || r.URL.Query().Get("node_type") != "vless" {
			t.Errorf("unexpected node identity: %s", r.URL.RawQuery)
		}
		switch r.URL.Path {
		case "/api/v1/server/UniProxy/config":
			if currentMode == "disabled" {
				w.Header().Set(api.NodeStateHeader, api.NodeStateDisabled)
				w.WriteHeader(http.StatusGone)
				_, _ = io.WriteString(w, `{"message":"Server is disabled"}`)
				return
			}
			if currentMode == "absent" {
				w.Header().Set(api.NodeStateHeader, api.NodeStateAbsent)
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Server does not exist"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"server_port": port, "protocol": "vless", "network": "tcp", "tls": 0,
				"tls_settings": map[string]any{}, "base_config": map[string]any{"push_interval": 1, "pull_interval": 1},
			})
		case "/api/v1/server/UniProxy/user":
			if currentMode == "disabled" {
				w.Header().Set(api.NodeStateHeader, api.NodeStateDisabled)
				w.WriteHeader(http.StatusGone)
				return
			}
			users := make([]map[string]any, 0, currentUserCount)
			for i := 0; i < currentUserCount; i++ {
				users = append(users, map[string]any{
					"id": i + 1, "uuid": "11111111-1111-1111-1111-111111111111", "speed_limit": 0, "device_limit": 2,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"users": users})
		case "/api/v1/server/UniProxy/status", "/api/v1/server/UniProxy/alive":
			mu.Lock()
			reported[r.URL.Path]++
			mu.Unlock()
			_, _ = io.WriteString(w, `{"status":"success","data":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	// Simulate a previous successful run that left credentials on disk. An
	// explicit disabled response at startup must win over that snapshot.
	staleStore := snapshot.New(cacheDir, api.ClientInfo{APIHost: server.URL, NodeID: 1, NodeType: "Vless"}, time.Hour)
	staleNode := &api.NodeInfo{NodeType: "Vless", NodeID: 1, Port: uint32(port), TransportProtocol: "tcp"}
	staleUsers := []api.UserInfo{{UID: 99, UUID: "stale-uuid", Email: "stale@example"}}
	if err := staleStore.Save(staleNode, &staleUsers, nil); err != nil {
		t.Fatalf("seed stale snapshot: %v", err)
	}

	panelConfig := &panel.Config{
		ConfigVersion: 1,
		LogConfig:     &panel.LogConfig{Level: "none", Format: "text"},
		Cache:         &panel.CacheConfig{Enable: true, Path: cacheDir, MaxAge: 3600},
		NodesConfig: []*panel.NodesConfig{{
			PanelType: "Xboard",
			ApiConfig: &api.Config{
				APIHost: server.URL, Key: "lifecycle-secret", NodeID: 1, NodeType: "vless",
				Timeout: 2, TokenInHeader: true,
			},
			ControllerConfig: &controller.Config{ListenIP: "127.0.0.1", UpdatePeriodic: 1},
		}},
	}
	config.ApplyDefaults(panelConfig, t.TempDir())
	p := panel.New(panelConfig)
	if err := p.Start(); err != nil {
		t.Fatalf("start disabled node: %v", err)
	}
	defer func() { _ = p.Close() }()

	statuses := p.DiagnosticStatus()
	if len(statuses) != 1 || statuses[0].Ready {
		t.Fatalf("disabled node must start idle, got %+v", statuses)
	}
	if statuses[0].LastError == "" {
		t.Fatalf("disabled reason missing from diagnostic status: %+v", statuses[0])
	}
	if entries, _ := os.ReadDir(cacheDir); len(entries) != 0 {
		t.Fatalf("disabled startup kept stale snapshot credentials: %v", entries)
	}
	if conn, dialErr := net.DialTimeout("tcp", address, 150*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		t.Fatal("disabled node is already listening")
	}

	mu.Lock()
	mode = "active"
	mu.Unlock()
	waitFor(t, 6*time.Second, "re-activation", func() bool {
		statuses := p.DiagnosticStatus()
		return len(statuses) == 1 && statuses[0].Ready && statuses[0].LastError == ""
	})
	waitForListener(t, address, true)
	waitFor(t, 6*time.Second, "status and alive reports", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return reported["/api/v1/server/UniProxy/status"] > 0 && reported["/api/v1/server/UniProxy/alive"] > 0
	})
	if entries, _ := os.ReadDir(cacheDir); len(entries) == 0 {
		t.Fatal("active node did not write a snapshot")
	}

	// Revoking the last eligible user must remove old access, not be treated as
	// a transient API error that leaves the previous user list running.
	mu.Lock()
	userCount = 0
	mu.Unlock()
	waitFor(t, 6*time.Second, "last user revocation", func() bool {
		statuses := p.DiagnosticStatus()
		return len(statuses) == 1 && statuses[0].Ready && statuses[0].Users == 0
	})
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("empty-user snapshot not written: entries=%v err=%v", entries, err)
	}
	snapshotData, err := os.ReadFile(cacheDir + string(os.PathSeparator) + entries[0].Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshotData) == 0 || bytesContains(snapshotData, []byte("11111111-1111-1111-1111-111111111111")) {
		t.Fatal("revoked user UUID survived in the refreshed snapshot")
	}

	mu.Lock()
	mode = "disabled"
	mu.Unlock()
	waitFor(t, 6*time.Second, "deactivation", func() bool {
		statuses := p.DiagnosticStatus()
		return len(statuses) == 1 && !statuses[0].Ready
	})
	waitForListener(t, address, false)
	if entries, _ := os.ReadDir(cacheDir); len(entries) != 0 {
		t.Fatalf("disabled node left cached credentials behind: %v", entries)
	}

	mu.Lock()
	mode = "absent"
	mu.Unlock()
	time.Sleep(1500 * time.Millisecond)
	statuses = p.DiagnosticStatus()
	if statuses[0].Ready || statuses[0].LastError == "" {
		t.Fatalf("absent node should remain idle with a reason: %+v", statuses[0])
	}
	waitForListener(t, address, false)
}

func waitFor(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func bytesContains(data, needle []byte) bool {
	return len(needle) > 0 && strings.Contains(string(data), string(needle))
}

func waitForListener(t *testing.T, address string, wantOpen bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", address, 150*time.Millisecond)
		open := err == nil
		if open {
			_ = conn.Close()
		}
		if open == wantOpen {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("listener %s open=%v, want open=%v", address, !wantOpen, wantOpen)
}
