package controller

import (
	"testing"

	"github.com/XrayR-project/XrayR/api"
)

// removedClient is a panel that reports the node as no longer existing, which is
// what Xboard answers (404 + X-Node-State: absent) after the node is deleted from
// the panel while this configuration still points at it.
type removedClient struct{ stubClient }

func (r *removedClient) GetNodeInfo() (*api.NodeInfo, error) {
	return nil, api.NodeRemovedError("/config", "test", 1)
}

func (r *removedClient) GetUserList() (*[]api.UserInfo, error) {
	return nil, api.NodeRemovedError("/user", "test", 1)
}

func newRemovedTestController(t *testing.T, users *[]api.UserInfo) *Controller {
	t.Helper()
	silenceLogs(t)
	c := newMonitorTestController(users)
	node := c.currentNode()
	c.apiClient = &removedClient{stubClient{node: node, users: users}}
	c.publishState(node, users, "")
	return c
}

func TestNodeMonitorTakesTheNodeDownWhenThePanelDeletedIt(t *testing.T) {
	users := []api.UserInfo{{UID: 1, Email: "a@example.com"}}
	c := newRemovedTestController(t, &users)

	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatalf("nodeInfoMonitor returned error: %v", err)
	}
	if !c.nodeDisabled.Load() {
		t.Fatal("a deleted node must be taken offline, not kept on its snapshot")
	}
	if node, kept, tag := c.runtimeSnapshot(); node != nil {
		t.Fatal("node still published after being deleted in the panel")
	} else if kept != nil {
		t.Fatal("a deleted node has no push endpoint, so its users must be dropped instead of retried")
	} else if tag != "" {
		t.Fatalf("tag must be cleared for a deleted node, got %q", tag)
	}

	status := c.DiagnosticStatus()
	if status.Ready {
		t.Fatal("diagnostics must not report a deleted node as ready")
	}
	if want := api.ErrNodeRemoved.Error(); status.LastError != want {
		t.Fatalf("last error = %q, want %q", status.LastError, want)
	}

	// Further rounds are no-ops while the panel keeps saying the node is gone.
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatalf("second nodeInfoMonitor returned error: %v", err)
	}
	if !c.nodeDisabled.Load() {
		t.Fatal("the node came back from a repeated deleted answer")
	}
}

// removedUsersClient returns the node configuration normally and reports the user
// list as deleted, which is the second call site in the node monitor.
type removedUsersClient struct{ stubClient }

func (r *removedUsersClient) GetUserList() (*[]api.UserInfo, error) {
	return nil, api.NodeRemovedError("/user", "test", 1)
}

func TestNodeMonitorTakesTheNodeDownWhenOnlyTheUserListSaysDeleted(t *testing.T) {
	users := []api.UserInfo{{UID: 1, Email: "a@example.com"}}
	silenceLogs(t)
	c := newMonitorTestController(&users)
	node := c.currentNode()
	c.apiClient = &removedUsersClient{stubClient{node: node, users: &users}}
	// No tag: taking the node down then needs no live xray-core instance.
	c.publishState(node, &users, "")

	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatalf("nodeInfoMonitor returned error: %v", err)
	}
	if !c.nodeDisabled.Load() {
		t.Fatal("a deleted answer on the user list must take the node down too")
	}
	if got := c.DiagnosticStatus().LastError; got != api.ErrNodeRemoved.Error() {
		t.Fatalf("last error = %q", got)
	}
}
