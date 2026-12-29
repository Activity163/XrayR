package controller

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/task"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/features/policy"
	"github.com/xtls/xray-core/features/stats"

	"github.com/XrayR-project/XrayR/api"
	"github.com/XrayR-project/XrayR/app/mydispatcher"
	"github.com/XrayR-project/XrayR/common/mylego"
	"github.com/XrayR-project/XrayR/common/serverstatus"
	"github.com/XrayR-project/XrayR/internal/snapshot"
	"github.com/XrayR-project/XrayR/observability"
	"github.com/XrayR-project/XrayR/service/diagnostics"
)

type LimitInfo struct {
	end               int64
	currentSpeedLimit int
	originSpeedLimit  uint64
}

type Controller struct {
	stateMu       sync.RWMutex
	closeOnce     sync.Once
	server        *core.Instance
	config        *Config
	clientInfo    api.ClientInfo
	apiClient     api.Client
	nodeInfo      *api.NodeInfo
	Tag           string
	userList      *[]api.UserInfo
	tasks         []periodicTask
	limitedUsers  map[api.UserInfo]LimitInfo
	warnedUsers   map[api.UserInfo]int
	panelType     string
	capabilities  api.PanelCapabilities
	ibm           inbound.Manager
	obm           outbound.Manager
	stm           stats.Manager
	pm            policy.Manager
	dispatcher    *mydispatcher.DefaultDispatcher
	startAt       time.Time
	logger        *log.Entry
	snapshotStore *snapshot.Store
	lastSync      time.Time
	lastError     string
}

type periodicTask struct {
	tag string
	*task.Periodic
}

// New return a Controller service with default parameters.
func New(server *core.Instance, client api.Client, config *Config, panelType string, capabilities api.PanelCapabilities) *Controller {
	clientInfo := client.Describe()
	logger := log.NewEntry(log.StandardLogger()).WithFields(log.Fields{
		"Host": clientInfo.APIHost,
		"Type": clientInfo.NodeType,
		"ID":   clientInfo.NodeID,
	})
	controller := &Controller{
		server:       server,
		config:       config,
		apiClient:    client,
		panelType:    panelType,
		capabilities: capabilities,
		ibm:          server.GetFeature(inbound.ManagerType()).(inbound.Manager),
		obm:          server.GetFeature(outbound.ManagerType()).(outbound.Manager),
		stm:          server.GetFeature(stats.ManagerType()).(stats.Manager),
		pm:           server.GetFeature(policy.ManagerType()).(policy.Manager),
		dispatcher:   server.GetFeature(mydispatcher.Type()).(*mydispatcher.DefaultDispatcher),
		startAt:      time.Now(),
		logger:       logger,
	}
	if config.SnapshotPath != "" {
		controller.snapshotStore = snapshot.New(config.SnapshotPath, clientInfo, time.Duration(config.SnapshotMaxAge)*time.Second)
	}

	return controller
}

// Start implement the Start() function of the service interface
func (c *Controller) Start() error {
	c.clientInfo = c.apiClient.Describe()
	newNodeInfo, nodeErr := c.apiClient.GetNodeInfo()
	var userInfo *[]api.UserInfo
	var rules *[]api.DetectRule
	if nodeErr == nil {
		userInfo, nodeErr = c.apiClient.GetUserList()
	}
	if nodeErr == nil && !c.config.DisableGetRule {
		if provider, ok := c.apiClient.(api.RuleProvider); ok {
			rules, _ = provider.GetNodeRule()
		}
	}
	if nodeErr != nil {
		if state, explicit := api.NodeStateFromError(nodeErr); explicit {
			// Explicit disabled/absent is authoritative. Never resurrect this
			// node from a snapshot; stay idle and let the periodic monitor
			// notice a later re-enable or recreation of the same node ID.
			c.deactivateNode(state, nodeErr)
			return c.startMonitors()
		}
	}
	if nodeErr != nil && c.snapshotStore != nil {
		var savedAt time.Time
		newNodeInfo, userInfo, rules, savedAt, nodeErr = c.snapshotStore.Load()
		if nodeErr == nil {
			c.logger.WithField("saved_at", savedAt).Warn("Panel is unavailable; using the last valid snapshot")
		}
	}
	if nodeErr != nil {
		return nodeErr
	}
	if err := validateRuntimeSnapshot(newNodeInfo, userInfo); err != nil {
		return err
	}
	newTag := c.buildNodeTagFor(newNodeInfo)
	c.stateMu.Lock()
	c.nodeInfo = newNodeInfo
	c.userList = userInfo
	c.Tag = newTag
	c.stateMu.Unlock()

	if err := c.addNewTag(newNodeInfo); err != nil {
		c.deactivateNode("", err)
		return err
	}
	if err := c.addNewUser(userInfo, newNodeInfo); err != nil {
		c.deactivateNode("", err)
		return err
	}
	if err := c.AddInboundLimiter(newTag, newNodeInfo.SpeedLimit, userInfo, c.config.GlobalDeviceLimitConfig); err != nil {
		c.logger.Print(err)
	}
	if rules != nil && len(*rules) > 0 {
		if err := c.UpdateRule(newTag, *rules); err != nil {
			c.logger.Print(err)
		}
	}
	if c.snapshotStore != nil {
		if err := c.snapshotStore.Save(newNodeInfo, userInfo, rules); err != nil {
			c.logger.WithError(err).Warn("Failed to save runtime snapshot")
		}
	}

	if c.config.AutoSpeedLimitConfig == nil {
		c.config.AutoSpeedLimitConfig = &AutoSpeedLimitConfig{}
	}
	if c.config.AutoSpeedLimitConfig.Limit > 0 {
		c.limitedUsers = make(map[api.UserInfo]LimitInfo)
		c.warnedUsers = make(map[api.UserInfo]int)
	}
	c.stateMu.Lock()
	c.lastSync = time.Now()
	c.lastError = ""
	c.stateMu.Unlock()
	observability.LastSync.WithLabelValues(c.panelType, newNodeInfo.NodeType).Set(float64(time.Now().Unix()))
	observability.Users.WithLabelValues(c.panelType, newNodeInfo.NodeType).Set(float64(len(*userInfo)))
	return c.startMonitors()
}

func (c *Controller) startMonitors() error {
	interval := time.Duration(c.config.UpdatePeriodic) * time.Second
	if interval <= 0 {
		return errors.New("UpdatePeriodic must be greater than zero")
	}
	c.tasks = append(c.tasks,
		periodicTask{tag: "node monitor", Periodic: &task.Periodic{Interval: interval, Execute: c.nodeInfoMonitor}},
		periodicTask{tag: "user monitor", Periodic: &task.Periodic{Interval: interval, Execute: c.userInfoMonitor}},
		// Always install the cert task. A node that starts disabled can later
		// be re-enabled with TLS and still needs certificate renewal.
		periodicTask{tag: "cert monitor", Periodic: &task.Periodic{Interval: time.Duration(c.config.UpdatePeriodic) * time.Minute, Execute: c.certMonitor}},
	)
	for i := range c.tasks {
		c.logger.Printf("Start %s periodic task", c.tasks[i].tag)
		go c.tasks[i].Start()
	}
	return nil
}

func validateRuntimeSnapshot(node *api.NodeInfo, users *[]api.UserInfo) error {
	if node == nil || node.Port == 0 {
		return errors.New("server port must be greater than zero")
	}
	if users == nil {
		return errors.New("user list is missing")
	}
	return nil
}

// Close implement the Close() function of the service interface
func (c *Controller) Close() error {
	var closeErr error
	c.closeOnce.Do(func() {
		for i := range c.tasks {
			if c.tasks[i].Periodic != nil {
				if err := c.tasks[i].Periodic.Close(); err != nil && closeErr == nil {
					closeErr = fmt.Errorf("%s periodic task close failed: %w", c.tasks[i].tag, err)
				}
			}
		}
		if closer, ok := c.apiClient.(api.Closer); ok {
			if err := closer.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
	})
	return closeErr
}

// DiagnosticStatus returns sanitized, low-cardinality runtime state.
func (c *Controller) DiagnosticStatus() diagnostics.NodeStatus {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	users := 0
	if c.userList != nil {
		users = len(*c.userList)
	}
	return diagnostics.NodeStatus{
		Panel: c.panelType, NodeID: c.clientInfo.NodeID, NodeType: c.clientInfo.NodeType,
		Ready: c.nodeInfo != nil && c.Tag != "", Users: users, LastSync: c.lastSync, LastError: c.lastError,
	}
}

func (c *Controller) nodeInfoMonitor() (err error) {
	// delay to start
	if time.Since(c.startAt) < time.Duration(c.config.UpdatePeriodic)*time.Second {
		return nil
	}

	// First fetch Node Info
	newNodeInfo, err := c.apiClient.GetNodeInfo()
	if err != nil {
		if err.Error() == api.NodeNotModified {
			c.stateMu.RLock()
			newNodeInfo = c.nodeInfo
			c.stateMu.RUnlock()
			if newNodeInfo == nil {
				// No active base exists to merge a 304 into (for example just
				// after an explicit disable). Force a full representation next
				// time instead of using a missing configuration.
				c.invalidateAPICache()
				return nil
			}
		} else if state, explicit := api.NodeStateFromError(err); explicit {
			c.deactivateNode(state, err)
			return nil
		} else {
			c.recordSyncError(fmt.Errorf("node sync failed: %w", err))
			return nil
		}
	}

	// Update User
	newUserInfo, err := c.apiClient.GetUserList()
	if err != nil {
		if err.Error() == api.UserNotModified {
			c.stateMu.RLock()
			newUserInfo = c.userList
			c.stateMu.RUnlock()
			if newUserInfo == nil {
				c.invalidateAPICache()
				return nil
			}
		} else if state, explicit := api.NodeStateFromError(err); explicit {
			c.deactivateNode(state, err)
			return nil
		} else {
			c.recordSyncError(fmt.Errorf("user sync failed: %w", err))
			return nil
		}
	}
	if validateErr := validateRuntimeSnapshot(newNodeInfo, newUserInfo); validateErr != nil {
		c.recordSyncError(validateErr)
		return nil
	}

	c.stateMu.RLock()
	currentNode, currentUsers, currentTag := c.nodeInfo, c.userList, c.Tag
	c.stateMu.RUnlock()

	// Apply a node change transactionally. Validate the complete replacement
	// before removing the active tag, then rebuild the previous snapshot if any
	// runtime operation fails.
	if currentNode == nil || !reflect.DeepEqual(currentNode, newNodeInfo) || currentTag == "" {
		if err := c.replaceNode(newNodeInfo, newUserInfo); err != nil {
			c.recordSyncError(err)
			return nil
		}
	} else if !reflect.DeepEqual(currentUsers, newUserInfo) {
		c.stateMu.Lock()
		if c.Tag != currentTag || c.nodeInfo == nil {
			c.stateMu.Unlock()
			return nil
		}
		deleted, added := compareUserList(currentUsers, newUserInfo)
		applyErr := error(nil)
		if len(deleted) > 0 {
			deletedEmail := make([]string, len(deleted))
			for i, u := range deleted {
				deletedEmail[i] = fmt.Sprintf("%s|%s|%d", currentTag, u.Email, u.UID)
			}
			if err := c.removeUsers(deletedEmail, currentTag); err != nil {
				applyErr = fmt.Errorf("remove users: %w", err)
			}
		}
		if applyErr == nil && len(added) > 0 {
			if err := c.addNewUser(&added, currentNode); err != nil {
				applyErr = fmt.Errorf("add users: %w", err)
			}
		}
		if applyErr == nil && len(added) > 0 {
			if err := c.UpdateInboundLimiter(currentTag, &added); err != nil {
				applyErr = fmt.Errorf("update limiter: %w", err)
			}
		}
		if applyErr == nil {
			c.userList = newUserInfo
			c.stateMu.Unlock()
			c.logger.Printf("%d user deleted, %d user added", len(deleted), len(added))
		} else {
			c.stateMu.Unlock()
			// Keep the old user list and force a full next poll so removal
			// failures are retried rather than silently accepting stale access.
			c.invalidateAPICache()
			c.recordSyncError(applyErr)
			return nil
		}
	}

	c.stateMu.RLock()
	activeNode, activeUsers, activeTag := c.nodeInfo, c.userList, c.Tag
	c.stateMu.RUnlock()
	if activeNode == nil || activeUsers == nil || activeTag == "" {
		return nil
	}

	var rules *[]api.DetectRule
	if !c.config.DisableGetRule && c.capabilities.Rules {
		if provider, ok := c.apiClient.(api.RuleProvider); ok {
			rules, err = provider.GetNodeRule()
			if err != nil {
				if err.Error() != api.RuleNotModified {
					c.logger.Printf("Get rule list failed: %s", err)
				}
			} else if rules != nil && len(*rules) > 0 {
				if err := c.UpdateRule(activeTag, *rules); err != nil {
					c.logger.Print(err)
				}
			}
		}
	}

	if c.snapshotStore != nil {
		if err := c.snapshotStore.Save(activeNode, activeUsers, rules); err != nil {
			c.logger.WithError(err).Warn("Failed to update runtime snapshot")
		}
	}
	now := time.Now()
	c.stateMu.Lock()
	c.lastSync, c.lastError = now, ""
	c.stateMu.Unlock()
	observability.LastSync.WithLabelValues(c.panelType, activeNode.NodeType).Set(float64(now.Unix()))
	observability.Users.WithLabelValues(c.panelType, activeNode.NodeType).Set(float64(len(*activeUsers)))
	return nil
}

// replaceNode installs a new node representation and rebuilds its runtime
// handlers transactionally. It is also the recovery path from idle/disabled.
func (c *Controller) replaceNode(newNodeInfo *api.NodeInfo, newUserInfo *[]api.UserInfo) error {
	newTag := c.buildNodeTagFor(newNodeInfo)
	if newNodeInfo.NodeType != "Shadowsocks-Plugin" {
		if _, err := InboundBuilder(c.config, newNodeInfo, newTag); err != nil {
			return fmt.Errorf("reject inbound config: %w", err)
		}
		if _, err := OutboundBuilder(c.config, newNodeInfo, newTag); err != nil {
			return fmt.Errorf("reject outbound config: %w", err)
		}
	}

	c.stateMu.Lock()
	oldNode, oldUsers, oldTag := c.nodeInfo, c.userList, c.Tag
	if oldTag != "" {
		if err := c.removeOldTag(oldTag); err != nil {
			c.stateMu.Unlock()
			return fmt.Errorf("remove previous runtime: %w", err)
		}
		_ = c.DeleteInboundLimiter(oldTag)
	}
	c.nodeInfo, c.userList, c.Tag = newNodeInfo, newUserInfo, newTag
	applyErr := c.addNewTag(newNodeInfo)
	if applyErr == nil {
		applyErr = c.addNewUser(newUserInfo, newNodeInfo)
	}
	if applyErr == nil {
		applyErr = c.AddInboundLimiter(newTag, newNodeInfo.SpeedLimit, newUserInfo, c.config.GlobalDeviceLimitConfig)
	}
	if applyErr == nil {
		c.stateMu.Unlock()
		return nil
	}

	_ = c.removeOldTag(newTag)
	_ = c.DeleteInboundLimiter(newTag)
	c.nodeInfo, c.userList, c.Tag = oldNode, oldUsers, oldTag
	rollbackErr := error(nil)
	if oldNode != nil && oldTag != "" {
		rollbackErr = c.addNewTag(oldNode)
		if rollbackErr == nil {
			rollbackErr = c.addNewUser(oldUsers, oldNode)
		}
		if rollbackErr == nil {
			rollbackErr = c.AddInboundLimiter(oldTag, oldNode.SpeedLimit, oldUsers, c.config.GlobalDeviceLimitConfig)
		}
	}
	c.stateMu.Unlock()
	if rollbackErr != nil {
		return fmt.Errorf("apply failed: %v; rollback failed: %w", applyErr, rollbackErr)
	}
	return fmt.Errorf("new node configuration rejected and rolled back: %w", applyErr)
}

func (c *Controller) invalidateAPICache() {
	if invalidator, ok := c.apiClient.(interface{ InvalidateCache() }); ok {
		invalidator.InvalidateCache()
	}
}

// deactivateNode stops serving immediately after an explicit disabled/absent
// signal. It intentionally does not clear the API adapter's polling ability:
// the periodic monitor remains alive and can reactivate the same node ID.
func (c *Controller) deactivateNode(state string, cause error) {
	c.stateMu.Lock()
	oldTag := c.Tag
	c.nodeInfo, c.userList, c.Tag = nil, nil, ""
	if cause != nil {
		c.lastError = cause.Error()
	}
	if oldTag != "" {
		if err := c.removeOldTag(oldTag); err != nil {
			c.logger.WithError(err).WithField("tag", oldTag).Warn("Failed to remove handlers while deactivating node")
		}
		_ = c.DeleteInboundLimiter(oldTag)
	}
	c.stateMu.Unlock()

	c.invalidateAPICache()
	if c.snapshotStore != nil {
		if err := c.snapshotStore.Remove(); err != nil {
			c.logger.WithError(err).Warn("Failed to remove snapshot for unavailable node")
		}
	}
	if state != "" {
		c.logger.WithField("node_state", state).Warn("Panel explicitly disabled or removed this node; serving stopped and cached snapshot removed; polling continues")
	}
}

func (c *Controller) recordSyncError(err error) {
	c.stateMu.Lock()
	c.lastError = err.Error()
	c.stateMu.Unlock()
	c.logger.WithError(err).Warn("Node synchronization failed; keeping the last valid runtime snapshot")
}

func (c *Controller) removeOldTag(oldTag string) (err error) {
	if oldTag == "" {
		return nil
	}
	inboundErr := c.removeInbound(oldTag)
	outboundErr := c.removeOutbound(oldTag)
	return errors.Join(inboundErr, outboundErr)
}

func (c *Controller) addNewTag(newNodeInfo *api.NodeInfo) (err error) {
	if newNodeInfo.NodeType != "Shadowsocks-Plugin" {
		inboundConfig, err := InboundBuilder(c.config, newNodeInfo, c.Tag)
		if err != nil {
			return err
		}
		err = c.addInbound(inboundConfig)
		if err != nil {

			return err
		}
		outBoundConfig, err := OutboundBuilder(c.config, newNodeInfo, c.Tag)
		if err != nil {

			return err
		}
		err = c.addOutbound(outBoundConfig)
		if err != nil {

			return err
		}

	} else {
		return c.addInboundForSSPlugin(*newNodeInfo)
	}
	return nil
}

func (c *Controller) addInboundForSSPlugin(newNodeInfo api.NodeInfo) (err error) {
	// Shadowsocks-Plugin require a separate inbound for other TransportProtocol likes: ws, grpc
	fakeNodeInfo := newNodeInfo
	fakeNodeInfo.TransportProtocol = "tcp"
	fakeNodeInfo.EnableTLS = false
	// Add a regular Shadowsocks inbound and outbound
	inboundConfig, err := InboundBuilder(c.config, &fakeNodeInfo, c.Tag)
	if err != nil {
		return err
	}
	err = c.addInbound(inboundConfig)
	if err != nil {

		return err
	}
	outBoundConfig, err := OutboundBuilder(c.config, &fakeNodeInfo, c.Tag)
	if err != nil {

		return err
	}
	err = c.addOutbound(outBoundConfig)
	if err != nil {

		return err
	}
	// Add an inbound for upper streaming protocol
	fakeNodeInfo = newNodeInfo
	fakeNodeInfo.Port++
	fakeNodeInfo.NodeType = "dokodemo-door"
	dokodemoTag := fmt.Sprintf("dokodemo-door_%s+1", c.Tag)
	inboundConfig, err = InboundBuilder(c.config, &fakeNodeInfo, dokodemoTag)
	if err != nil {
		return err
	}
	err = c.addInbound(inboundConfig)
	if err != nil {

		return err
	}
	outBoundConfig, err = OutboundBuilder(c.config, &fakeNodeInfo, dokodemoTag)
	if err != nil {

		return err
	}
	err = c.addOutbound(outBoundConfig)
	if err != nil {

		return err
	}
	return nil
}

func (c *Controller) addNewUser(userInfo *[]api.UserInfo, nodeInfo *api.NodeInfo) (err error) {
	users := make([]*protocol.User, 0)
	switch nodeInfo.NodeType {
	case "V2ray", "Vmess", "Vless":
		if nodeInfo.EnableVless || (nodeInfo.NodeType == "Vless" && nodeInfo.NodeType != "Vmess") {
			users = c.buildVlessUser(userInfo, nodeInfo)
		} else {
			users = c.buildVmessUser(userInfo)
		}
	case "Trojan":
		users = c.buildTrojanUser(userInfo)
	case "Shadowsocks":
		users = c.buildSSUser(userInfo, nodeInfo.CypherMethod)
	case "Shadowsocks-Plugin":
		users = c.buildSSPluginUser(userInfo)
	default:
		return fmt.Errorf("unsupported node type: %s", nodeInfo.NodeType)
	}

	err = c.addUsers(users, c.Tag)
	if err != nil {
		return err
	}
	c.logger.Printf("Added %d new users", len(*userInfo))
	return nil
}

func compareUserList(old, new *[]api.UserInfo) (deleted, added []api.UserInfo) {
	mSrc := make(map[api.UserInfo]byte) // 按源数组建索引
	mAll := make(map[api.UserInfo]byte) // 源+目所有元素建索引

	var set []api.UserInfo // 交集

	// 1.源数组建立map
	for _, v := range *old {
		mSrc[v] = 0
		mAll[v] = 0
	}
	// 2.目数组中，存不进去，即重复元素，所有存不进去的集合就是并集
	for _, v := range *new {
		l := len(mAll)
		mAll[v] = 1
		if l != len(mAll) { // 长度变化，即可以存
			l = len(mAll)
		} else { // 存不了，进并集
			set = append(set, v)
		}
	}
	// 3.遍历交集，在并集中找，找到就从并集中删，删完后就是补集（即并-交=所有变化的元素）
	for _, v := range set {
		delete(mAll, v)
	}
	// 4.此时，mall是补集，所有元素去源中找，找到就是删除的，找不到的必定能在目数组中找到，即新加的
	for v := range mAll {
		_, exist := mSrc[v]
		if exist {
			deleted = append(deleted, v)
		} else {
			added = append(added, v)
		}
	}

	return deleted, added
}

func formatUserTag(tag string, user *api.UserInfo) string {
	return fmt.Sprintf("%s|%s|%d", tag, user.Email, user.UID)
}

func limitUser(c *Controller, user api.UserInfo, silentUsers *[]api.UserInfo, tag string) {
	c.limitedUsers[user] = LimitInfo{
		end:               time.Now().Unix() + int64(c.config.AutoSpeedLimitConfig.LimitDuration*60),
		currentSpeedLimit: c.config.AutoSpeedLimitConfig.LimitSpeed,
		originSpeedLimit:  user.SpeedLimit,
	}
	c.logger.Printf("Limit User: %s Speed: %d End: %s", formatUserTag(tag, &user), c.config.AutoSpeedLimitConfig.LimitSpeed, time.Unix(c.limitedUsers[user].end, 0).Format("01-02 15:04:05"))
	user.SpeedLimit = uint64((c.config.AutoSpeedLimitConfig.LimitSpeed * 1000000) / 8)
	*silentUsers = append(*silentUsers, user)
}

func (c *Controller) userInfoMonitor() (err error) {
	if time.Since(c.startAt) < time.Duration(c.config.UpdatePeriodic)*time.Second {
		return nil
	}

	// Take one consistent state snapshot. nodeInfoMonitor replaces these
	// pointers rather than mutating the values they point to.
	c.stateMu.RLock()
	nodeSnapshot := c.nodeInfo
	tag := c.Tag
	usersSnapshot := c.userList
	lastSync := c.lastSync
	lastError := c.lastError
	c.stateMu.RUnlock()
	if nodeSnapshot == nil || usersSnapshot == nil || tag == "" {
		return nil
	}

	if c.capabilities.NodeStatusReport {
		if reporter, ok := c.apiClient.(api.NodeStatusReporter); ok {
			info, statusErr := serverstatus.Collect()
			if statusErr != nil {
				c.logger.WithError(statusErr).Warn("Some system metrics are unavailable; reporting partial node status")
			}
			status := &api.NodeStatus{
				CPU: info.CPU, Mem: info.MemPercent, Disk: info.DiskPercent, Uptime: info.Uptime,
				MemTotal: info.MemTotal, MemUsed: info.MemUsed,
				SwapTotal: info.SwapTotal, SwapUsed: info.SwapUsed,
				DiskTotal: info.DiskTotal, DiskUsed: info.DiskUsed,
				Users: len(*usersSnapshot), Goroutines: runtime.NumGoroutine(),
				SyncError: lastError,
			}
			if !lastSync.IsZero() {
				status.LastSyncAt = lastSync.Unix()
			}
			if reportErr := reporter.ReportNodeStatus(status); reportErr != nil {
				c.logger.Print(reportErr)
				if state, explicit := api.NodeStateFromError(reportErr); explicit {
					c.deactivateNode(state, reportErr)
					return nil
				}
			}
		}
	}

	if c.config.AutoSpeedLimitConfig.Limit > 0 && len(c.limitedUsers) > 0 {
		c.logger.Printf("Limited users:")
		toReleaseUsers := make([]api.UserInfo, 0)
		for user, limitInfo := range c.limitedUsers {
			if time.Now().Unix() > limitInfo.end {
				user.SpeedLimit = limitInfo.originSpeedLimit
				toReleaseUsers = append(toReleaseUsers, user)
				c.logger.Printf("User: %s Speed: %d End: nil (Unlimit)", formatUserTag(tag, &user), user.SpeedLimit)
				delete(c.limitedUsers, user)
			} else {
				c.logger.Printf("User: %s Speed: %d End: %s", formatUserTag(tag, &user), limitInfo.currentSpeedLimit, time.Unix(c.limitedUsers[user].end, 0).Format("01-02 15:04:05"))
			}
		}
		if len(toReleaseUsers) > 0 {
			if err := c.UpdateInboundLimiter(tag, &toReleaseUsers); err != nil {
				c.logger.Print(err)
			}
		}
	}

	var userTraffic []api.UserTraffic
	var upCounterList []stats.Counter
	var downCounterList []stats.Counter
	AutoSpeedLimit := int64(c.config.AutoSpeedLimitConfig.Limit)
	UpdatePeriodic := int64(c.config.UpdatePeriodic)
	limitedUsers := make([]api.UserInfo, 0)
	for _, user := range *usersSnapshot {
		userTag := formatUserTag(tag, &user)
		up, down, upCounter, downCounter := c.getTraffic(userTag)
		if down > 0 {
			c.logger.Printf("Traffic counted: tag=%s up=%d down=%d", userTag, up, down)
		}
		if up > 0 || down > 0 {
			if AutoSpeedLimit > 0 {
				if down > AutoSpeedLimit*1000000*UpdatePeriodic/8 || up > AutoSpeedLimit*1000000*UpdatePeriodic/8 {
					if _, ok := c.limitedUsers[user]; !ok {
						if c.config.AutoSpeedLimitConfig.WarnTimes == 0 {
							limitUser(c, user, &limitedUsers, tag)
						} else {
							c.warnedUsers[user]++
							if c.warnedUsers[user] > c.config.AutoSpeedLimitConfig.WarnTimes {
								limitUser(c, user, &limitedUsers, tag)
								delete(c.warnedUsers, user)
							}
						}
					}
				} else {
					delete(c.warnedUsers, user)
				}
			}
			userTraffic = append(userTraffic, api.UserTraffic{UID: user.UID, Email: user.Email, Upload: up, Download: down})
			if upCounter != nil {
				upCounterList = append(upCounterList, upCounter)
			}
			if downCounter != nil {
				downCounterList = append(downCounterList, downCounter)
			}
		} else {
			delete(c.warnedUsers, user)
		}
	}
	if len(limitedUsers) > 0 {
		if err := c.UpdateInboundLimiter(tag, &limitedUsers); err != nil {
			c.logger.Print(err)
		}
	}
	if len(userTraffic) > 0 {
		c.logger.Printf("Reporting %d user(s) traffic to panel", len(userTraffic))
		var reportErr error
		if c.capabilities.TrafficReport {
			if reporter, ok := c.apiClient.(api.TrafficReporter); ok {
				if !c.config.DisableUploadTraffic {
					reportErr = reporter.ReportUserTraffic(&userTraffic)
				}
			} else if !c.config.DisableUploadTraffic {
				reportErr = errors.New("panel does not implement its declared traffic reporting capability")
			}
		} else if !c.config.DisableUploadTraffic {
			reportErr = errors.New("panel does not support traffic reporting")
		}
		if reportErr != nil {
			observability.TrafficFailures.WithLabelValues(c.panelType).Inc()
			c.logger.Print(reportErr)
			if state, explicit := api.NodeStateFromError(reportErr); explicit {
				c.deactivateNode(state, reportErr)
				return nil
			}
		} else {
			c.resetTraffic(&upCounterList, &downCounterList)
		}
	}

	if c.capabilities.OnlineUserReport {
		if reporter, ok := c.apiClient.(api.OnlineUserReporter); ok {
			if onlineDevice, onlineErr := c.GetOnlineDevice(tag); onlineErr != nil {
				c.logger.Print(onlineErr)
			} else if len(*onlineDevice) > 0 || c.capabilities.OnlineUserReportEmpty {
				if onlineErr = reporter.ReportNodeOnlineUsers(onlineDevice); onlineErr != nil {
					c.logger.Print(onlineErr)
					if state, explicit := api.NodeStateFromError(onlineErr); explicit {
						c.deactivateNode(state, onlineErr)
						return nil
					}
				} else {
					if len(*onlineDevice) > 0 {
						c.logger.Printf("Report %d online users", len(*onlineDevice))
					}
				}
			}
		}
	}

	if c.capabilities.IllegalReport {
		if reporter, ok := c.apiClient.(api.IllegalReporter); ok {
			if detectResult, detectErr := c.GetDetectResult(tag); detectErr != nil {
				c.logger.Print(detectErr)
			} else if len(*detectResult) > 0 {
				if detectErr = reporter.ReportIllegal(detectResult); detectErr != nil {
					c.logger.Print(detectErr)
					if state, explicit := api.NodeStateFromError(detectErr); explicit {
						c.deactivateNode(state, detectErr)
						return nil
					}
				} else {
					c.logger.Printf("Report %d illegal behaviors", len(*detectResult))
				}
			}
		}
	}
	return nil
}

func (c *Controller) buildNodeTagFor(nodeInfo *api.NodeInfo) string {
	return fmt.Sprintf("%s_%s_%d", nodeInfo.NodeType, c.config.ListenIP, nodeInfo.Port)
}

// func (c *Controller) logPrefix() string {
// 	return fmt.Sprintf("[%s] %s(ID=%d)", c.clientInfo.APIHost, c.nodeInfo.NodeType, c.nodeInfo.NodeID)
// }

// Check Cert
func (c *Controller) certMonitor() error {
	c.stateMu.RLock()
	currentNode := c.nodeInfo
	c.stateMu.RUnlock()
	if currentNode != nil && currentNode.EnableTLS && c.config.EnableREALITY == false && c.config.CertConfig != nil {
		switch c.config.CertConfig.CertMode {
		case "dns", "http", "tls":
			lego, err := mylego.New(c.config.CertConfig)
			if err != nil {
				c.logger.Print(err)
			}
			// Xray-core supports the OcspStapling certification hot renew
			_, _, _, err = lego.RenewCert()
			if err != nil {
				c.logger.Print(err)
			}
		}
	}
	return nil
}
