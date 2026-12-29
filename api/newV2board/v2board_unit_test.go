package newV2board

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/XrayR-project/XrayR/api"
)

const minimalVlessConfig = `{"server_port":443,"network":"tcp","tls":0,"tls_settings":{}}`

func TestTokenInHeaderAndLegacyQuery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		inHeader   bool
		wantQuery  string
		wantHeader string
	}{
		{name: "header", inHeader: true, wantQuery: "", wantHeader: "test-secret"},
		{name: "legacy-query", inHeader: false, wantQuery: "test-secret", wantHeader: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotQuery, gotHeader, gotNodeID, gotNodeType string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotQuery = r.URL.Query().Get("token")
				gotHeader = r.Header.Get("X-Node-Token")
				gotNodeID = r.URL.Query().Get("node_id")
				gotNodeType = r.URL.Query().Get("node_type")
				_, _ = io.WriteString(w, minimalVlessConfig)
			}))
			defer server.Close()

			client := New(&api.Config{
				APIHost: server.URL, Key: "test-secret", NodeID: 7, NodeType: "Vless",
				TokenInHeader: tc.inHeader, Timeout: 2,
			})
			if _, err := client.GetNodeInfo(); err != nil {
				t.Fatalf("GetNodeInfo: %v", err)
			}
			if gotQuery != tc.wantQuery || gotHeader != tc.wantHeader {
				t.Fatalf("token placement: query=%q header=%q", gotQuery, gotHeader)
			}
			if gotNodeID != "7" || gotNodeType != "vless" {
				t.Fatalf("node parameters: id=%q type=%q", gotNodeID, gotNodeType)
			}
		})
	}
}

func TestNodeTypeNormalization(t *testing.T) {
	for _, tc := range []struct {
		input       string
		enableVless bool
		wantType    string
		wantAPI     string
		wantVless   bool
		response    string
	}{
		{input: "vmess", wantType: "Vmess", wantAPI: "vmess", response: minimalVlessConfig},
		{input: "VMess", wantType: "Vmess", wantAPI: "vmess", response: minimalVlessConfig},
		{input: "vless", wantType: "Vless", wantAPI: "vless", wantVless: true, response: minimalVlessConfig},
		{input: "V2ray", enableVless: true, wantType: "V2ray", wantAPI: "vless", wantVless: true, response: minimalVlessConfig},
		{input: "shadowsocks", wantType: "Shadowsocks", wantAPI: "shadowsocks", response: `{"server_port":8388,"cipher":"aes-256-gcm"}`},
		{input: "trojan", wantType: "Trojan", wantAPI: "trojan", response: `{"server_port":443,"host":"example.com","server_name":"example.com"}`},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var gotNodeType string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotNodeType = r.URL.Query().Get("node_type")
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()

			client := New(&api.Config{
				APIHost: server.URL, Key: "key", NodeID: 1, NodeType: tc.input,
				EnableVless: tc.enableVless, Timeout: 2,
			})
			if client.NodeType != tc.wantType {
				t.Fatalf("canonical type = %q, want %q", client.NodeType, tc.wantType)
			}
			node, err := client.GetNodeInfo()
			if err != nil {
				t.Fatalf("GetNodeInfo(%q): %v", tc.input, err)
			}
			if gotNodeType != tc.wantAPI {
				t.Fatalf("API node_type = %q, want %q", gotNodeType, tc.wantAPI)
			}
			if node.EnableVless != tc.wantVless {
				t.Fatalf("EnableVless = %v, want %v", node.EnableVless, tc.wantVless)
			}
		})
	}
}

func TestVlessNetworkSettingsCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name      string
		nodeType  string
		enable    bool
		config    string
		checkNode func(t *testing.T, node *api.NodeInfo)
	}{
		{
			name: "camelCase websocket vless", nodeType: "Vless",
			config: `{"server_port":443,"network":"ws","tls":1,"flow":"","decryption":"test-decryption",
				"networkSettings":{"path":"/xboard-ws","headers":{"Host":"ws.example.com"}},
				"tls_settings":{"server_name":"edge.example.com"}}`,
			checkNode: func(t *testing.T, node *api.NodeInfo) {
				if node.Path != "/xboard-ws" || node.Host != "ws.example.com" || !node.EnableVless || node.Decryption != "test-decryption" {
					t.Fatalf("unexpected node: %+v", node)
				}
			},
		},
		{
			name: "camelCase grpc with EnableVless", nodeType: "V2ray", enable: true,
			config: `{"server_port":443,"network":"grpc","tls":0,"networkSettings":{"serviceName":"grpc-service"}}`,
			checkNode: func(t *testing.T, node *api.NodeInfo) {
				if node.ServiceName != "grpc-service" || !node.EnableVless {
					t.Fatalf("unexpected node: %+v", node)
				}
			},
		},
		{
			name: "xhttp mode extra headers", nodeType: "Vless",
			config: `{"server_port":443,"network":"xhttp","tls":1,
				"networkSettings":{"path":"/xh","host":"xh.example.com","mode":"packet-up","headers":{"Host":"xh.example.com","X-Test":"yes"},"extra":{"xPaddingBytes":"100-1000","xmux":{"maxConcurrency":"4-8"}}},
				"tls_settings":{"server_name":"xh.example.com"}}`,
			checkNode: func(t *testing.T, node *api.NodeInfo) {
				if node.Path != "/xh" || node.Host != "xh.example.com" || node.Mode != "packet-up" {
					t.Fatalf("unexpected xhttp fields: %+v", node)
				}
				if node.Headers["X-Test"] != "yes" || node.Headers["Host"] != "xh.example.com" {
					t.Fatalf("headers lost: %#v", node.Headers)
				}
				var extra map[string]any
				if err := json.Unmarshal(node.Extra, &extra); err != nil || extra["xPaddingBytes"] != "100-1000" {
					t.Fatalf("extra lost: %s (%v)", node.Extra, err)
				}
			},
		},
		{
			name: "legacy snake_case still supported", nodeType: "Vless",
			config: `{"server_port":443,"network":"ws","tls":0,"network_settings":{"path":"/legacy","headers":{"Host":"legacy.example.com"}}}`,
			checkNode: func(t *testing.T, node *api.NodeInfo) {
				if node.Path != "/legacy" || node.Host != "legacy.example.com" {
					t.Fatalf("legacy settings lost: %+v", node)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.config)
			}))
			defer server.Close()
			client := New(&api.Config{APIHost: server.URL, Key: "key", NodeID: 1, NodeType: tc.nodeType, EnableVless: tc.enable, Timeout: 2})
			node, err := client.GetNodeInfo()
			if err != nil {
				t.Fatalf("GetNodeInfo: %v", err)
			}
			tc.checkNode(t, node)
		})
	}
}

func TestEmptyUsersAndPerUserDeviceLimit(t *testing.T) {
	var mu sync.Mutex
	userResponse := `{"users":[]}`
	etag := `"empty-users"`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = io.WriteString(w, userResponse)
	}))
	defer server.Close()

	client := New(&api.Config{APIHost: server.URL, Key: "key", NodeID: 1, NodeType: "Vless", Timeout: 2})
	users, err := client.GetUserList()
	if err != nil {
		t.Fatalf("empty users must be valid: %v", err)
	}
	if users == nil || len(*users) != 0 {
		t.Fatalf("expected a non-nil empty list, got %#v", users)
	}
	if _, err := client.GetUserList(); err == nil || err.Error() != api.UserNotModified {
		t.Fatalf("expected 304 UserNotModified, got %v", err)
	}

	mu.Lock()
	userResponse = `{"users":[{"id":1,"uuid":"uuid-1","speed_limit":10,"device_limit":3},{"id":2,"uuid":"uuid-2","speed_limit":0,"device_limit":0}]}`
	etag = `"two-users"`
	mu.Unlock()
	client.InvalidateCache()
	users, err = client.GetUserList()
	if err != nil || len(*users) != 2 {
		t.Fatalf("users: %v %#v", err, users)
	}
	if (*users)[0].DeviceLimit != 3 || (*users)[1].DeviceLimit != 0 {
		t.Fatalf("panel device limits not applied: %+v", *users)
	}

	override := New(&api.Config{APIHost: server.URL, Key: "key", NodeID: 1, NodeType: "Vless", DeviceLimit: 5, Timeout: 2})
	users, err = override.GetUserList()
	if err != nil {
		t.Fatalf("override users: %v", err)
	}
	if (*users)[0].DeviceLimit != 5 || (*users)[1].DeviceLimit != 5 {
		t.Fatalf("local DeviceLimit must override panel: %+v", *users)
	}
}

func TestShadowsocksPluginOptions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		response   string
		wantHeader bool
		wantPath   string
	}{
		{
			name:       "legacy obfs field",
			response:   `{"server_port":8388,"cipher":"aes-256-gcm","obfs":"http","obfs_settings":{"path":"/legacy"}}`,
			wantHeader: true, wantPath: "/legacy",
		},
		{
			name:       "xboard plugin plugin_opts",
			response:   `{"server_port":8388,"cipher":"aes-256-gcm","plugin":"obfs-local","plugin_opts":"obfs=http;obfs-host=example.com;obfs-path=/plugin"}`,
			wantHeader: true, wantPath: "/plugin",
		},
		{
			name:     "unsupported plugin ignored",
			response: `{"server_port":8388,"cipher":"aes-256-gcm","plugin":"v2ray-plugin","plugin_opts":"mode=websocket"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			client := New(&api.Config{APIHost: server.URL, Key: "key", NodeID: 1, NodeType: "shadowsocks", Timeout: 2})
			node, err := client.GetNodeInfo()
			if err != nil {
				t.Fatalf("GetNodeInfo: %v", err)
			}
			if tc.wantHeader {
				if len(node.Header) == 0 || !strings.Contains(string(node.Header), tc.wantPath) {
					t.Fatalf("simple-obfs header missing path %q: %s", tc.wantPath, node.Header)
				}
			} else if len(node.Header) != 0 {
				t.Fatalf("unsupported plugin should not emit header: %s", node.Header)
			}
		})
	}
}

func TestFormatRealityDestination(t *testing.T) {
	for _, tc := range []struct{ dest, sni, port, want string }{
		{"", "www.microsoft.com", "443", "www.microsoft.com:443"},
		{"www.example.com", "www.microsoft.com", "8443", "www.example.com:8443"},
		{"www.example.com:9443", "www.microsoft.com", "443", "www.example.com:9443"},
		{"443", "www.microsoft.com", "8443", "443"},
		{"/run/reality.sock", "", "443", "/run/reality.sock"},
		{"", "www.microsoft.com", "", "www.microsoft.com:443"},
	} {
		if got := formatRealityDestination(tc.dest, tc.sni, tc.port); got != tc.want {
			t.Errorf("formatRealityDestination(%q,%q,%q)=%q want %q", tc.dest, tc.sni, tc.port, got, tc.want)
		}
	}
}

func TestReportsUseXboardContract(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies[r.URL.Path] = append(bodies[r.URL.Path], string(body))
		mu.Unlock()
		if r.URL.Query().Get("token") != "" || r.Header.Get("X-Node-Token") != "secret" {
			t.Errorf("report request did not use header token: url=%s", r.URL.String())
		}
		_, _ = io.WriteString(w, `{"status":"success","data":true}`)
	}))
	defer server.Close()
	client := New(&api.Config{APIHost: server.URL, Key: "secret", NodeID: 1, NodeType: "Vless", TokenInHeader: true, Timeout: 2})
	status := &api.NodeStatus{
		CPU: 12.5, Uptime: 99, Users: 2, Goroutines: 17, MemTotal: 100, MemUsed: 40,
		SwapTotal: 20, SwapUsed: 5, DiskTotal: 500, DiskUsed: 100, LastSyncAt: 1700000000, SyncError: "last error",
	}
	if err := client.ReportNodeStatus(status); err != nil {
		t.Fatalf("ReportNodeStatus: %v", err)
	}
	online := []api.OnlineUser{{UID: 1, IP: "1.1.1.1"}, {UID: 1, IP: "1.1.1.1"}, {UID: 1, IP: "2.2.2.2"}, {UID: 2, IP: "3.3.3.3"}, {UID: 0, IP: "ignored"}}
	if err := client.ReportNodeOnlineUsers(&online); err != nil {
		t.Fatalf("ReportNodeOnlineUsers: %v", err)
	}
	if err := client.ReportNodeOnlineUsers(&[]api.OnlineUser{}); err != nil {
		t.Fatalf("empty online report: %v", err)
	}

	mu.Lock()
	statusBodies := append([]string(nil), bodies["/api/v1/server/UniProxy/status"]...)
	aliveBodies := append([]string(nil), bodies["/api/v1/server/UniProxy/alive"]...)
	mu.Unlock()
	if len(statusBodies) != 1 || len(aliveBodies) != 2 {
		t.Fatalf("unexpected report counts: status=%d alive=%d", len(statusBodies), len(aliveBodies))
	}
	statusBody := statusBodies[0]
	var statusPayload map[string]any
	if err := json.Unmarshal([]byte(statusBody), &statusPayload); err != nil {
		t.Fatalf("decode status: %v (%s)", err, statusBody)
	}
	mem := statusPayload["mem"].(map[string]any)
	syncInfo := statusPayload["sync"].(map[string]any)
	if statusPayload["cpu"] != 12.5 || statusPayload["users"] != float64(2) || statusPayload["goroutines"] != float64(17) {
		t.Fatalf("unexpected status payload: %s", statusBody)
	}
	if mem["total"] != float64(100) || mem["used"] != float64(40) || statusPayload["swap"].(map[string]any)["used"] != float64(5) {
		t.Fatalf("resource counters lost: %s", statusBody)
	}
	if syncInfo["error"] != "last error" || syncInfo["last_sync_at"] != float64(1700000000) {
		t.Fatalf("sync state lost: %s", statusBody)
	}
	if aliveBodies[0] != `{"1":["1.1.1.1","2.2.2.2"],"2":["3.3.3.3"]}` && aliveBodies[0] != `{"1":["2.2.2.2","1.1.1.1"],"2":["3.3.3.3"]}` {
		t.Fatalf("unexpected non-empty alive payload: %s", aliveBodies[0])
	}
	if aliveBodies[1] != "{}" {
		t.Fatalf("empty heartbeat must be {}, got %s", aliveBodies[1])
	}

	var devices map[string][]string
	if err := json.Unmarshal([]byte(aliveBodies[0]), &devices); err != nil {
		t.Fatalf("decode alive: %v (%s)", err, aliveBodies[0])
	}
	if len(devices["1"]) != 2 || len(devices["2"]) != 1 {
		t.Fatalf("online aggregation/dedup failed: %s", aliveBodies[0])
	}
}

func TestExplicitNodeStateErrorsOnlyWithMatchingHeader(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		header       string
		wantState    string
		wantExplicit bool
	}{
		{name: "disabled", status: 410, header: "disabled", wantState: api.NodeStateDisabled, wantExplicit: true},
		{name: "absent", status: 404, header: "absent", wantState: api.NodeStateAbsent, wantExplicit: true},
		{name: "bare404", status: 404},
		{name: "wrong-header", status: 410, header: "absent"},
		{name: "wrong-status", status: 404, header: "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.header != "" {
					w.Header().Set(api.NodeStateHeader, tc.header)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"message":"state"}`)
			}))
			defer server.Close()
			client := New(&api.Config{APIHost: server.URL, Key: "key", NodeID: 1, NodeType: "Vless", Timeout: 2})
			_, err := client.GetNodeInfo()
			if err == nil {
				t.Fatal("expected an error")
			}
			state, explicit := api.NodeStateFromError(err)
			if explicit != tc.wantExplicit || state != tc.wantState {
				t.Fatalf("state=%q explicit=%v err=%v", state, explicit, err)
			}
			if !tc.wantExplicit {
				var apiErr *api.APIError
				if !strings.Contains(err.Error(), "HTTP") || !errorAs(err, &apiErr) {
					t.Fatalf("expected classified APIError, got %T %v", err, err)
				}
			}
		})
	}
}

func errorAs(err error, target **api.APIError) bool {
	for err != nil {
		if typed, ok := err.(*api.APIError); ok {
			*target = typed
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}

func TestMalformedResponseDoesNotPoisonETag(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	valid := false
	seenIfNoneMatch := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		seenIfNoneMatch = append(seenIfNoneMatch, r.Header.Get("If-None-Match"))
		w.Header().Set("ETag", `"v1"`)
		if !valid {
			_, _ = io.WriteString(w, `{not-json`)
			return
		}
		_, _ = io.WriteString(w, minimalVlessConfig)
	}))
	defer server.Close()
	client := New(&api.Config{APIHost: server.URL, Key: "key", NodeID: 1, NodeType: "Vless", Timeout: 2})
	if _, err := client.GetNodeInfo(); err == nil {
		t.Fatal("malformed JSON must fail")
	}
	if got := client.getETag("node"); got != "" {
		t.Fatalf("malformed response poisoned ETag: %q", got)
	}
	mu.Lock()
	valid = true
	mu.Unlock()
	if _, err := client.GetNodeInfo(); err != nil {
		t.Fatalf("valid retry failed: %v", err)
	}
	mu.Lock()
	seen := append([]string(nil), seenIfNoneMatch...)
	mu.Unlock()
	if len(seen) != 2 || seen[1] != "" {
		t.Fatalf("retry sent poisoned If-None-Match: %#v", seen)
	}
	client.InvalidateCache()
	if got := client.getETag("node"); got != "" {
		t.Fatalf("InvalidateCache did not clear ETag: %q", got)
	}
}
