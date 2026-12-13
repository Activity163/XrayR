package snapshot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/XrayR-project/XrayR/api"
)

func testClientInfo() api.ClientInfo {
	return api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 12, NodeType: "Vless"}
}

func testNode() *api.NodeInfo {
	return &api.NodeInfo{
		NodeType: "Vless",
		NodeID:   12,
		Port:     443,
		REALITYConfig: &api.REALITYConfig{
			Dest:       "www.example.com:443",
			PrivateKey: "super-secret-private-key",
		},
	}
}

func testUsers() *[]api.UserInfo {
	return &[]api.UserInfo{{UID: 1, Email: "a@example.com", UUID: "uuid-1"}}
}

func testRules() *[]api.DetectRule {
	return &[]api.DetectRule{{ID: 5, Pattern: regexp.MustCompile(`blocked\.example`)}, {ID: 6}}
}

func newStore(t *testing.T, maxAge time.Duration) *Store {
	t.Helper()
	return New(t.TempDir(), testClientInfo(), maxAge)
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	store := newStore(t, time.Hour)
	require.NoError(t, store.Save(testNode(), testUsers(), testRules()))

	node, users, rules, savedAt, err := store.Load()

	require.NoError(t, err)
	require.NotNil(t, node)
	assert.Equal(t, "Vless", node.NodeType)
	assert.Equal(t, uint32(443), node.Port)
	require.Len(t, *users, 1)
	assert.Equal(t, "a@example.com", (*users)[0].Email)
	require.Len(t, *rules, 1, "rules without a pattern are dropped")
	assert.Equal(t, 5, (*rules)[0].ID)
	assert.Equal(t, `blocked\.example`, (*rules)[0].Pattern.String())
	assert.False(t, savedAt.IsZero())
}

func TestSaveRequiresNodeAndUsers(t *testing.T) {
	store := newStore(t, time.Hour)

	assert.Error(t, store.Save(nil, testUsers(), nil))
	assert.Error(t, store.Save(testNode(), nil, nil))
}

func TestSaveNeverPersistsRealityPrivateKey(t *testing.T) {
	store := newStore(t, time.Hour)
	require.NoError(t, store.Save(testNode(), testUsers(), nil))

	data, err := os.ReadFile(store.path())
	require.NoError(t, err)
	assert.NotContains(t, string(data), "super-secret-private-key")

	node, _, _, _, err := store.Load()
	require.NoError(t, err)
	require.NotNil(t, node.REALITYConfig)
	assert.Empty(t, node.REALITYConfig.PrivateKey)
	assert.Equal(t, "www.example.com:443", node.REALITYConfig.Dest)
}

func TestLoadRejectsExpiredSnapshot(t *testing.T) {
	store := newStore(t, time.Hour)
	require.NoError(t, store.Save(testNode(), testUsers(), nil))

	expired := New(store.directory, testClientInfo(), time.Nanosecond)
	time.Sleep(time.Millisecond)

	_, _, _, _, err := expired.Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expired")
}

func TestLoadIgnoresMaxAgeWhenDisabled(t *testing.T) {
	store := newStore(t, 0)
	require.NoError(t, store.Save(testNode(), testUsers(), nil))

	_, _, _, _, err := store.Load()
	assert.NoError(t, err)
}

func TestLoadRejectsTamperedChecksum(t *testing.T) {
	store := newStore(t, time.Hour)
	require.NoError(t, store.Save(testNode(), testUsers(), nil))

	data, err := os.ReadFile(store.path())
	require.NoError(t, err)
	var payload Payload
	require.NoError(t, json.Unmarshal(data, &payload))
	payload.Users[0].Email = "attacker@example.com"
	tampered, err := json.Marshal(payload)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(store.path(), tampered, 0o600))

	_, _, _, _, err = store.Load()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "checksum")
}

func TestLoadRejectsSnapshotFromAnotherNode(t *testing.T) {
	store := newStore(t, time.Hour)
	require.NoError(t, store.Save(testNode(), testUsers(), nil))

	other := New(store.directory, api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 99, NodeType: "Vless"}, time.Hour)

	_, _, _, _, err := other.Load()
	require.Error(t, err)
	// The message differs per platform ("no such file or directory" on Linux,
	// "The system cannot find the file specified." on Windows); only the os
	// error kind matters: another node's file simply does not exist.
	assert.ErrorIs(t, err, os.ErrNotExist, "each node has its own snapshot file")
}

func TestLoadRejectsIncompleteSnapshot(t *testing.T) {
	store := newStore(t, time.Hour)
	require.NoError(t, store.Save(&api.NodeInfo{NodeType: "Vless", NodeID: 12, Port: 0}, testUsers(), nil))

	_, _, _, _, err := store.Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "incomplete")
}

func TestSaveAndLoadEmptyUserList(t *testing.T) {
	store := newStore(t, time.Hour)
	require.NoError(t, store.Save(testNode(), &[]api.UserInfo{}, nil))

	data, err := os.ReadFile(store.path())
	require.NoError(t, err)
	assert.Contains(t, string(data), `"users": []`, "an empty list is persisted as an array, not null")

	node, users, _, _, err := store.Load()
	require.NoError(t, err, "a node whose users were all removed must still restart from its snapshot")
	require.NotNil(t, node)
	require.NotNil(t, users)
	assert.Empty(t, *users)
}

func TestLoadRejectsNullUserList(t *testing.T) {
	store := newStore(t, time.Hour)
	payload := Payload{Version: Version, Identity: store.identity, SavedAt: time.Now().UTC(), Node: *testNode(), Users: nil}
	checksum, err := payloadChecksum(payload)
	require.NoError(t, err)
	payload.Checksum = checksum
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(store.directory, 0o700))
	require.NoError(t, os.WriteFile(store.path(), data, 0o600))

	_, _, _, _, err = store.Load()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "incomplete")
}

func TestIdentityIsStableAcrossHostCaseAndPath(t *testing.T) {
	upper := Identity(api.ClientInfo{APIHost: "https://Panel.Example.com/api", NodeID: 12, NodeType: "VLESS"})
	lower := Identity(api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 12, NodeType: "vless"})

	assert.Equal(t, lower, upper)
}

func TestIdentityIgnoresTheNodeType(t *testing.T) {
	vless := Identity(api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 12, NodeType: "Vless"})
	shadowsocks := Identity(api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 12, NodeType: "Shadowsocks"})
	otherNode := Identity(api.ClientInfo{APIHost: "https://panel.example.com", NodeID: 13, NodeType: "Vless"})

	assert.Equal(t, vless, shadowsocks, "a type change must reuse the same snapshot file")
	assert.NotEqual(t, vless, otherNode)
}

// writeSnapshotFile stores a payload under an explicit file name, which is how a
// snapshot written by an older build looks on disk.
func writeSnapshotFile(t *testing.T, directory, name string, payload Payload) string {
	t.Helper()
	checksum, err := payloadChecksum(payload)
	require.NoError(t, err)
	payload.Checksum = checksum
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(directory, 0o700))
	path := filepath.Join(directory, name)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func legacyPayload(info api.ClientInfo, nodeType string, savedAt time.Time) Payload {
	return Payload{
		Version:  Version,
		Identity: legacyIdentity(info.APIHost, info.NodeID, nodeType),
		SavedAt:  savedAt,
		Node:     api.NodeInfo{NodeType: nodeType, NodeID: info.NodeID, Port: 443},
		Users:    []api.UserInfo{{UID: 1, Email: "a@example.com", UUID: "uuid-1"}},
	}
}

func TestLoadAdoptsLegacySnapshotAfterUpgrade(t *testing.T) {
	store := newStore(t, time.Hour)
	legacy := legacyPayload(testClientInfo(), "Shadowsocks", time.Now().UTC())
	legacyPath := writeSnapshotFile(t, store.directory, legacy.Identity+".json", legacy)

	node, users, _, savedAt, err := store.Load()

	require.NoError(t, err, "an upgrade must not lose the only configuration the node has")
	assert.Equal(t, "Shadowsocks", node.NodeType)
	require.Len(t, *users, 1)
	assert.False(t, savedAt.IsZero(), "the original timestamp is preserved, not refreshed")
	_, err = os.Stat(store.path())
	assert.NoError(t, err, "the snapshot is adopted under the new file name")
	_, err = os.Stat(legacyPath)
	assert.ErrorIs(t, err, os.ErrNotExist, "the legacy file name is gone")
}

func TestSavePrunesLegacyOrphansOfThisNodeOnly(t *testing.T) {
	store := newStore(t, time.Hour)
	info := testClientInfo()

	orphan := legacyPayload(info, "Vmess", time.Now().Add(-48*time.Hour).UTC())
	orphanPath := writeSnapshotFile(t, store.directory, orphan.Identity+".json", orphan)

	otherNode := api.ClientInfo{APIHost: info.APIHost, NodeID: 99, NodeType: "Vless"}
	foreign := legacyPayload(otherNode, "Vless", time.Now().UTC())
	foreignPath := writeSnapshotFile(t, store.directory, foreign.Identity+".json", foreign)

	require.NoError(t, store.Save(testNode(), testUsers(), nil))

	_, err := os.Stat(orphanPath)
	assert.ErrorIs(t, err, os.ErrNotExist, "this node's stale type snapshot is removed")
	_, err = os.Stat(foreignPath)
	assert.NoError(t, err, "another node's snapshot in the same directory is kept")
}

func TestSaveDropsThePerUserPasswordAndLoadRestoresIt(t *testing.T) {
	store := newStore(t, time.Hour)
	users := &[]api.UserInfo{{UID: 1, Email: "a@example.com", UUID: "uuid-1", Passwd: "uuid-1"}}

	require.NoError(t, store.Save(testNode(), users, nil))

	data, err := os.ReadFile(store.path())
	require.NoError(t, err)
	assert.NotContains(t, string(data), `"Passwd": "uuid-1"`, "the password must not be written to disk")

	_, loaded, _, _, err := store.Load()
	require.NoError(t, err)
	require.Len(t, *loaded, 1)
	assert.Equal(t, "uuid-1", (*loaded)[0].Passwd, "the adapter derives it from the UUID")
}
