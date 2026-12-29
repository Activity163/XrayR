package snapshot

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/XrayR-project/XrayR/api"
)

func TestEmptyUserSnapshotReplacesRevokedCredentials(t *testing.T) {
	dir := t.TempDir()
	info := api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 1, NodeType: "Vless"}
	store := New(dir, info, time.Hour)
	node := &api.NodeInfo{NodeType: "Vless", NodeID: 1, Port: 443, TransportProtocol: "tcp"}

	before := []api.UserInfo{{UID: 7, UUID: "revoked-uuid", Email: "old@example"}}
	if err := store.Save(node, &before, nil); err != nil {
		t.Fatalf("save non-empty snapshot: %v", err)
	}
	empty := []api.UserInfo{}
	if err := store.Save(node, &empty, nil); err != nil {
		t.Fatalf("save empty snapshot: %v", err)
	}
	loadedNode, loadedUsers, _, _, err := store.Load()
	if err != nil {
		t.Fatalf("load empty snapshot: %v", err)
	}
	if loadedNode == nil || loadedUsers == nil || len(*loadedUsers) != 0 {
		t.Fatalf("old credentials survived empty replacement: node=%v users=%#v", loadedNode, loadedUsers)
	}
}

func TestRemoveDeletesSnapshotAndIsIdempotent(t *testing.T) {
	store := New(t.TempDir(), api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 2, NodeType: "Vmess"}, time.Hour)
	node := &api.NodeInfo{NodeType: "Vmess", NodeID: 2, Port: 8443}
	users := []api.UserInfo{{UID: 1, UUID: "uuid"}}
	if err := store.Save(node, &users, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := store.Remove(); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(store.path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot still exists: %v", err)
	}
	if err := store.Remove(); err != nil {
		t.Fatalf("second remove should be a no-op: %v", err)
	}
	if _, _, _, _, err := store.Load(); err == nil {
		t.Fatal("removed snapshot still loads")
	}
}

func TestSnapshotKeepsREALITYPrivateKeyOutOfDisk(t *testing.T) {
	store := New(t.TempDir(), api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 3, NodeType: "Vless"}, time.Hour)
	node := &api.NodeInfo{
		NodeType: "Vless", NodeID: 3, Port: 443, EnableREALITY: true,
		REALITYConfig: &api.REALITYConfig{Dest: "example.com:443", PrivateKey: "must-not-be-written"},
	}
	users := []api.UserInfo{}
	if err := store.Save(node, &users, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := os.ReadFile(store.path())
	if err != nil {
		t.Fatalf("read snapshot file: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("empty snapshot file")
	}
	if bytes.Contains(data, []byte("must-not-be-written")) {
		t.Fatalf("snapshot leaked private key")
	}
}
