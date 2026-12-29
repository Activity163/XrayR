package controller_test

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/XrayR-project/XrayR/api"
	"github.com/XrayR-project/XrayR/common/mylego"
	. "github.com/XrayR-project/XrayR/service/controller"
)

func TestBuildV2ray(t *testing.T) {
	nodeInfo := &api.NodeInfo{
		NodeType:          "V2ray",
		NodeID:            1,
		Port:              1145,
		SpeedLimit:        0,
		AlterID:           2,
		TransportProtocol: "ws",
		Host:              "test.test.tk",
		Path:              "v2ray",
		EnableTLS:         false,
	}
	certConfig := &mylego.CertConfig{
		CertMode:   "http",
		CertDomain: "test.test.tk",
		Provider:   "alidns",
		Email:      "test@gmail.com",
	}
	config := &Config{
		CertConfig: certConfig,
	}
	_, err := InboundBuilder(config, nodeInfo, "test_tag")
	if err != nil {
		t.Error(err)
	}
}

func TestBuildTrojan(t *testing.T) {
	nodeInfo := &api.NodeInfo{
		NodeType:          "Trojan",
		NodeID:            1,
		Port:              1145,
		SpeedLimit:        0,
		AlterID:           2,
		TransportProtocol: "tcp",
		Host:              "trojan.test.tk",
		Path:              "v2ray",
		EnableTLS:         false,
	}
	DNSEnv := make(map[string]string)
	DNSEnv["ALICLOUD_ACCESS_KEY"] = "aaa"
	DNSEnv["ALICLOUD_SECRET_KEY"] = "bbb"
	certConfig := &mylego.CertConfig{
		CertMode:   "dns",
		CertDomain: "trojan.test.tk",
		Provider:   "alidns",
		Email:      "test@gmail.com",
		DNSEnv:     DNSEnv,
	}
	config := &Config{
		CertConfig: certConfig,
	}
	_, err := InboundBuilder(config, nodeInfo, "test_tag")
	if err != nil {
		t.Error(err)
	}
}

func TestBuildSS(t *testing.T) {
	nodeInfo := &api.NodeInfo{
		NodeType:          "Shadowsocks",
		NodeID:            1,
		Port:              1145,
		SpeedLimit:        0,
		AlterID:           2,
		CypherMethod:      "aes-256-gcm",
		TransportProtocol: "tcp",
		Host:              "test.test.tk",
		Path:              "v2ray",
		EnableTLS:         false,
	}
	DNSEnv := make(map[string]string)
	DNSEnv["ALICLOUD_ACCESS_KEY"] = "aaa"
	DNSEnv["ALICLOUD_SECRET_KEY"] = "bbb"
	certConfig := &mylego.CertConfig{
		CertMode:   "dns",
		CertDomain: "trojan.test.tk",
		Provider:   "alidns",
		Email:      "test@me.com",
		DNSEnv:     DNSEnv,
	}
	config := &Config{
		CertConfig: certConfig,
	}
	_, err := InboundBuilder(config, nodeInfo, "test_tag")
	if err != nil {
		t.Error(err)
	}
}

func TestBuildPanelREALITYWithoutLocalConfig(t *testing.T) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	nodeInfo := &api.NodeInfo{
		NodeType: "Vless", NodeID: 9, Port: 443, TransportProtocol: "tcp",
		EnableTLS: true, EnableVless: true, EnableREALITY: true,
		REALITYConfig: &api.REALITYConfig{
			Dest: "www.microsoft.com:443", ServerNames: []string{"www.microsoft.com"},
			PrivateKey: base64.RawURLEncoding.EncodeToString(key.Bytes()), ShortIds: []string{""},
		},
	}
	config := &Config{EnableREALITY: true, DisableLocalREALITYConfig: true, REALITYConfigs: nil}
	if _, err := InboundBuilder(config, nodeInfo, "reality_panel_tag"); err != nil {
		t.Fatalf("panel-supplied REALITY must not depend on local REALITYConfigs: %v", err)
	}
}

func TestBuildVLESSXHTTPWithModeExtraAndHeaders(t *testing.T) {
	nodeInfo := &api.NodeInfo{
		NodeType: "Vless", NodeID: 10, Port: 443, TransportProtocol: "xhttp",
		EnableTLS: false, EnableVless: true, Decryption: "none",
		Path: "/xh", Host: "xh.example.com", Mode: "packet-up",
		Headers: map[string]string{"Host": "xh.example.com", "X-Test": "yes"},
		Extra:   json.RawMessage(`{"xPaddingBytes":"100-1000","xmux":{"maxConcurrency":"4-8"}}`),
	}
	if _, err := InboundBuilder(&Config{}, nodeInfo, "vless_xhttp_tag"); err != nil {
		t.Fatalf("xhttp settings rejected by xray-core: %v", err)
	}
}
