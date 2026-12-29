package newV2board

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	stdnet "net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/bitly/go-simplejson"
	"github.com/go-resty/resty/v2"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/infra/conf"

	"github.com/XrayR-project/XrayR/api"
)

// APIClient create an api client to the panel.
type APIClient struct {
	client        *resty.Client
	APIHost       string
	NodeID        int
	Key           string
	NodeType      string
	EnableVless   bool
	VlessFlow     string
	SpeedLimit    float64
	DeviceLimit   int
	LocalRuleList []api.DetectRule
	resp          atomic.Value
	eTags         map[string]string
	eTagMu        sync.Mutex
	TokenInHeader bool
}

// canonicalNodeType normalizes user input to the historical protocol names
// used throughout XrayR. Validation accepts any casing; runtime dispatch must
// not depend on the operator remembering capital letters.
func canonicalNodeType(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "v2ray":
		return "V2ray"
	case "vmess":
		return "Vmess"
	case "vless":
		return "Vless"
	case "trojan":
		return "Trojan"
	case "shadowsocks":
		return "Shadowsocks"
	default:
		return strings.TrimSpace(value)
	}
}

// New create an api instance
func New(apiConfig *api.Config) *APIClient {
	client := resty.New()
	client.SetRetryCount(3)
	if apiConfig.Timeout > 0 {
		client.SetTimeout(time.Duration(apiConfig.Timeout) * time.Second)
	} else {
		client.SetTimeout(5 * time.Second)
	}
	client.OnError(func(req *resty.Request, err error) {
		if v, ok := err.(*resty.ResponseError); ok {
			// v.Response contains the last response from the server
			// v.Err contains the original error
			log.Print(v.Err)
		}
	})
	client.SetBaseURL(apiConfig.APIHost)

	nodeTypeName := canonicalNodeType(apiConfig.NodeType)
	var nodeType string
	if strings.EqualFold(nodeTypeName, "V2ray") && apiConfig.EnableVless {
		nodeType = "vless"
	} else {
		nodeType = strings.ToLower(nodeTypeName)
	}
	queryParams := map[string]string{
		"node_id":   strconv.Itoa(apiConfig.NodeID),
		"node_type": nodeType,
	}
	if apiConfig.TokenInHeader {
		// Xboard accepts X-Node-Token. Keeping the secret out of the URL stops
		// it from leaking into reverse-proxy, CDN, and access logs.
		client.SetHeader("X-Node-Token", apiConfig.Key)
	} else {
		// Compatibility for older V2board-family panels.
		queryParams["token"] = apiConfig.Key
	}
	client.SetQueryParams(queryParams)
	// Read local rule list
	localRuleList := readLocalRuleList(apiConfig.RuleListPath)
	apiClient := &APIClient{
		client:        client,
		NodeID:        apiConfig.NodeID,
		Key:           apiConfig.Key,
		APIHost:       apiConfig.APIHost,
		NodeType:      nodeTypeName,
		EnableVless:   apiConfig.EnableVless,
		VlessFlow:     apiConfig.VlessFlow,
		SpeedLimit:    apiConfig.SpeedLimit,
		DeviceLimit:   apiConfig.DeviceLimit,
		LocalRuleList: localRuleList,
		eTags:         make(map[string]string),
		TokenInHeader: apiConfig.TokenInHeader,
	}
	return apiClient
}

func (c *APIClient) getETag(key string) string {
	c.eTagMu.Lock()
	defer c.eTagMu.Unlock()
	return c.eTags[key]
}

func (c *APIClient) setETag(key, value string) {
	c.eTagMu.Lock()
	defer c.eTagMu.Unlock()
	c.eTags[key] = value
}

// InvalidateCache makes the next poll fetch a full node and user payload.
// It is used after an explicit disabled/absent signal so a later re-enable
// cannot be answered with 304 against a cached ETag and leave the controller
// with no configuration to restore.
func (c *APIClient) InvalidateCache() {
	c.eTagMu.Lock()
	defer c.eTagMu.Unlock()
	c.eTags = make(map[string]string)
}

// readLocalRuleList reads the local rule list file
func readLocalRuleList(path string) (LocalRuleList []api.DetectRule) {
	LocalRuleList = make([]api.DetectRule, 0)

	if path != "" {
		// open the file
		file, err := os.Open(path)
		defer file.Close()
		// handle errors while opening
		if err != nil {
			log.Printf("Error when opening file: %s", err)
			return LocalRuleList
		}

		fileScanner := bufio.NewScanner(file)

		// read line by line
		for fileScanner.Scan() {
			LocalRuleList = append(LocalRuleList, api.DetectRule{
				ID:      -1,
				Pattern: regexp.MustCompile(fileScanner.Text()),
			})
		}
		// handle first encountered error while reading
		if err := fileScanner.Err(); err != nil {
			log.Fatalf("Error while reading file: %s", err)
			return
		}
	}

	return LocalRuleList
}

// Describe return a description of the client
func (c *APIClient) Describe() api.ClientInfo {
	return api.ClientInfo{APIHost: c.APIHost, NodeID: c.NodeID, Key: c.Key, NodeType: c.NodeType}
}

// Debug set the client debug for client
func (c *APIClient) Debug() {
	c.client.SetDebug(true)
}

func (c *APIClient) assembleURL(path string) string {
	return c.APIHost + path
}

func (c *APIClient) parseResponse(res *resty.Response, path string, err error) (*simplejson.Json, error) {
	statusCode := 0
	if res != nil {
		statusCode = res.StatusCode()
		state := strings.ToLower(strings.TrimSpace(res.Header().Get(api.NodeStateHeader)))
		if (statusCode == 410 && state == api.NodeStateDisabled) ||
			(statusCode == 404 && state == api.NodeStateAbsent) {
			return nil, &api.NodeStateError{
				State: state, Operation: path, Panel: "Xboard",
				NodeID: c.NodeID, StatusCode: statusCode,
			}
		}
	}
	if err != nil || statusCode >= 400 {
		return nil, api.ClassifyError(path, "Xboard", c.NodeID, statusCode, err)
	}

	rtn, err := simplejson.NewJson(res.Body())
	if err != nil {
		return nil, api.ClassifyError(path, "Xboard", c.NodeID, statusCode, fmt.Errorf("invalid JSON response"))
	}

	return rtn, nil
}

// GetNodeInfo will pull NodeInfo Config from panel
func (c *APIClient) GetNodeInfo() (nodeInfo *api.NodeInfo, err error) {
	server := new(serverConfig)
	path := "/api/v1/server/UniProxy/config"

	res, err := c.client.R().
		SetHeader("If-None-Match", c.getETag("node")).
		ForceContentType("application/json").
		Get(path)

	// Etag identifier for a specific version of a resource. StatusCode = 304 means no changed
	if res == nil {
		return nil, api.ClassifyError(path, "Xboard", c.NodeID, 0, err)
	}
	if res.StatusCode() == 304 {
		return nil, errors.New(api.NodeNotModified)
	}

	nodeInfoResp, err := c.parseResponse(res, path, err)
	if err != nil {
		return nil, err
	}
	b, _ := nodeInfoResp.Encode()
	if err := json.Unmarshal(b, server); err != nil {
		return nil, api.ClassifyError(path, "Xboard", c.NodeID, res.StatusCode(), fmt.Errorf("decode node config: %w", err))
	}

	if server.ServerPort == 0 {
		return nil, errors.New("server port must > 0")
	}

	switch c.NodeType {
	case "V2ray", "Vmess", "Vless":
		nodeInfo, err = c.parseV2rayNodeResponse(server)
	case "Trojan":
		nodeInfo, err = c.parseTrojanNodeResponse(server)
	case "Shadowsocks":
		nodeInfo, err = c.parseSSNodeResponse(server)
	default:
		return nil, fmt.Errorf("unsupported node type: %s", c.NodeType)
	}

	if err != nil {
		return nil, fmt.Errorf("parse node info failed: %s, \nError: %v", res.String(), err)
	}

	// Cache the valid representation only after every parse/validation step.
	// Caching an ETag for a malformed response would pin the client to a 304
	// forever even though it never managed to use that representation.
	c.resp.Store(server)
	if eTag := res.Header().Get("Etag"); eTag != "" {
		c.setETag("node", eTag)
	}
	return nodeInfo, nil
}

// GetUserList will pull user form panel
func (c *APIClient) GetUserList() (UserList *[]api.UserInfo, err error) {
	var users []*user
	path := "/api/v1/server/UniProxy/user"

	switch c.NodeType {
	case "V2ray", "Trojan", "Shadowsocks", "Vmess", "Vless":
		break
	default:
		return nil, fmt.Errorf("unsupported node type: %s", c.NodeType)
	}

	res, err := c.client.R().
		SetHeader("If-None-Match", c.getETag("users")).
		ForceContentType("application/json").
		Get(path)

	// Etag identifier for a specific version of a resource. StatusCode = 304 means no changed
	if res == nil {
		return nil, api.ClassifyError(path, "Xboard", c.NodeID, 0, err)
	}
	if res.StatusCode() == 304 {
		return nil, errors.New(api.UserNotModified)
	}

	usersResp, err := c.parseResponse(res, path, err)
	if err != nil {
		return nil, err
	}
	b, _ := usersResp.Get("users").Encode()
	if err := json.Unmarshal(b, &users); err != nil {
		return nil, api.ClassifyError(path, "Xboard", c.NodeID, res.StatusCode(), fmt.Errorf("decode users: %w", err))
	}
	// An empty list is a valid response: the last eligible user may have been
	// deleted, banned, or expired. Treating it as a transport error kept the
	// previous user list active indefinitely.

	userList := make([]api.UserInfo, len(users))
	for i := 0; i < len(users); i++ {
		u := api.UserInfo{
			UID:  users[i].Id,
			UUID: users[i].Uuid,
		}

		// Support 1.7.1 speed limit
		if c.SpeedLimit > 0 {
			u.SpeedLimit = uint64(c.SpeedLimit * 1000000 / 8)
		} else {
			u.SpeedLimit = uint64(users[i].SpeedLimit * 1000000 / 8)
		}

		// A non-zero local setting overrides the panel; zero defers to the
		// per-user value returned by Xboard (zero there means unlimited).
		u.DeviceLimit = users[i].DeviceLimit
		if c.DeviceLimit > 0 {
			u.DeviceLimit = c.DeviceLimit
		}
		u.Email = u.UUID + "@v2board.user"
		if c.NodeType == "Shadowsocks" {
			u.Passwd = u.UUID
		}
		userList[i] = u
	}

	if eTag := res.Header().Get("Etag"); eTag != "" {
		c.setETag("users", eTag)
	}
	return &userList, nil
}

// ReportUserTraffic reports the user traffic
func (c *APIClient) ReportUserTraffic(userTraffic *[]api.UserTraffic) error {
	path := "/api/v1/server/UniProxy/push"

	// json structure: {uid1: [u, d], uid2: [u, d], uid1: [u, d], uid3: [u, d]}
	data := make(map[int][]int64, len(*userTraffic))
	for _, traffic := range *userTraffic {
		data[traffic.UID] = []int64{traffic.Upload, traffic.Download}
	}

	res, err := c.client.R().SetBody(data).ForceContentType("application/json").Post(path)
	_, err = c.parseResponse(res, path, err)
	if err != nil {
		return err
	}

	return nil
}

// GetNodeRule implements the API interface
func (c *APIClient) GetNodeRule() (*[]api.DetectRule, error) {
	stored := c.resp.Load()
	if stored == nil {
		return nil, errors.New("node configuration has not been loaded")
	}
	routes := stored.(*serverConfig).Routes

	ruleList := c.LocalRuleList

	for i := range routes {
		if routes[i].Action == "block" {
			ruleList = append(ruleList, api.DetectRule{
				ID:      i,
				Pattern: regexp.MustCompile(strings.Join(routes[i].Match, "|")),
			})
		}
	}

	return &ruleList, nil
}

// ReportNodeStatus implements the API interface
func (c *APIClient) ReportNodeStatus(nodeStatus *api.NodeStatus) (err error) {
	if nodeStatus == nil {
		return errors.New("node status is nil")
	}
	payload := map[string]any{
		"cpu":        nodeStatus.CPU,
		"uptime":     nodeStatus.Uptime,
		"users":      nodeStatus.Users,
		"goroutines": nodeStatus.Goroutines,
		"mem": map[string]uint64{
			"total": nodeStatus.MemTotal,
			"used":  nodeStatus.MemUsed,
		},
		"swap": map[string]uint64{
			"total": nodeStatus.SwapTotal,
			"used":  nodeStatus.SwapUsed,
		},
		"disk": map[string]uint64{
			"total": nodeStatus.DiskTotal,
			"used":  nodeStatus.DiskUsed,
		},
		"sync": map[string]any{
			"error":        nodeStatus.SyncError,
			"last_sync_at": nodeStatus.LastSyncAt,
		},
	}
	path := "/api/v1/server/UniProxy/status"
	res, err := c.client.R().SetBody(payload).ForceContentType("application/json").Post(path)
	if _, err := c.parseResponse(res, path, err); err != nil {
		return err
	}
	return nil
}

// ReportNodeOnlineUsers implements the API interface
func (c *APIClient) ReportNodeOnlineUsers(onlineUserList *[]api.OnlineUser) error {
	devices := make(map[int][]string)
	seen := make(map[int]map[string]struct{})
	if onlineUserList != nil {
		for _, online := range *onlineUserList {
			if online.UID <= 0 || strings.TrimSpace(online.IP) == "" {
				continue
			}
			if seen[online.UID] == nil {
				seen[online.UID] = make(map[string]struct{})
			}
			if _, exists := seen[online.UID][online.IP]; exists {
				continue
			}
			seen[online.UID][online.IP] = struct{}{}
			devices[online.UID] = append(devices[online.UID], online.IP)
		}
	}
	// An initialized empty map marshals as {}, which Xboard treats as "nobody
	// online" and uses to clear stale per-user device counts.
	path := "/api/v1/server/UniProxy/alive"
	res, err := c.client.R().SetBody(devices).ForceContentType("application/json").Post(path)
	if _, err := c.parseResponse(res, path, err); err != nil {
		return err
	}
	return nil
}

// ReportIllegal implements the API interface
func (c *APIClient) ReportIllegal(detectResultList *[]api.DetectResult) error {
	return nil
}

// parseTrojanNodeResponse parse the response for the given nodeInfo format
func (c *APIClient) parseTrojanNodeResponse(s *serverConfig) (*api.NodeInfo, error) {
	// Create GeneralNodeInfo
	nodeInfo := &api.NodeInfo{
		NodeType:          c.NodeType,
		NodeID:            c.NodeID,
		Port:              uint32(s.ServerPort),
		TransportProtocol: "tcp",
		EnableTLS:         true,
		Host:              s.Host,
		ServiceName:       s.ServerName,
		NameServerConfig:  s.parseDNSConfig(),
	}
	return nodeInfo, nil
}

// parseSSNodeResponse parse the response for the given nodeInfo format
func (c *APIClient) parseSSNodeResponse(s *serverConfig) (*api.NodeInfo, error) {
	var header json.RawMessage

	obfsMode := strings.ToLower(strings.TrimSpace(s.Obfs))
	obfsPath := s.ObfsSettings.Path
	plugin := strings.ToLower(strings.TrimSpace(s.Plugin))
	if obfsMode == "" && (plugin == "obfs" || plugin == "obfs-local") {
		opts := parsePluginOptions(s.PluginOpts)
		if strings.EqualFold(opts["obfs"], "http") {
			obfsMode = "http"
			if obfsPath == "" {
				obfsPath = opts["obfs-path"]
			}
		}
	}
	if obfsMode == "http" {
		path := "/"
		if p := obfsPath; p != "" {
			if strings.HasPrefix(p, "/") {
				path = p
			} else {
				path += p
			}
		}
		h := simplejson.New()
		h.Set("type", "http")
		h.SetPath([]string{"request", "path"}, path)
		header, _ = h.Encode()
	}
	// Create GeneralNodeInfo
	return &api.NodeInfo{
		NodeType:          c.NodeType,
		NodeID:            c.NodeID,
		Port:              uint32(s.ServerPort),
		TransportProtocol: "tcp",
		CypherMethod:      s.Cipher,
		ServerKey:         s.ServerKey, // shadowsocks2022 share key
		NameServerConfig:  s.parseDNSConfig(),
		Header:            header,
	}, nil
}

func parsePluginOptions(raw string) map[string]string {
	result := make(map[string]string)
	for _, pair := range strings.Split(raw, ";") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		key, value, found := strings.Cut(pair, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			continue
		}
		if !found {
			value = "true"
		}
		result[key] = strings.TrimSpace(value)
	}
	return result
}

func networkHost(settings networkSettings) string {
	if settings.Headers == nil {
		return ""
	}
	var headers map[string]string
	if err := json.Unmarshal(*settings.Headers, &headers); err != nil {
		return ""
	}
	for key, value := range headers {
		if strings.EqualFold(key, "Host") {
			return value
		}
	}
	return ""
}

// mergeNetworkSettings keeps the camelCase values used by Xboard and only lets
// a non-zero snake_case value override them. Older V2board derivatives that
// send only network_settings for VLESS continue to work.
func mergeNetworkSettings(base, override networkSettings) networkSettings {
	if override.Path != "" {
		base.Path = override.Path
	}
	if override.Host != "" {
		base.Host = override.Host
	}
	if override.Headers != nil {
		base.Headers = override.Headers
	}
	if override.ServiceName != "" {
		base.ServiceName = override.ServiceName
	}
	if override.Header != nil {
		base.Header = override.Header
	}
	if override.Mode != "" {
		base.Mode = override.Mode
	}
	if len(override.Extra) > 0 && string(override.Extra) != "null" {
		base.Extra = override.Extra
	}
	return base
}

func formatRealityDestination(rawDest, sni, serverPort string) string {
	dest := strings.TrimSpace(rawDest)
	if dest == "" {
		dest = strings.TrimSpace(sni)
	}
	if dest == "" {
		return ""
	}
	// Xboard accepts already-qualified host:port targets, a bare local port,
	// and Unix socket paths. Those must not have another :server_port appended.
	if strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "@") {
		return dest
	}
	if _, _, err := stdnet.SplitHostPort(dest); err == nil {
		return dest
	}
	if _, err := strconv.Atoi(dest); err == nil {
		return dest
	}
	port := strings.TrimSpace(serverPort)
	if port == "" {
		port = "443"
	}
	host := strings.Trim(dest, "[]")
	return stdnet.JoinHostPort(host, port)
}

// parseV2rayNodeResponse parse the response for the given nodeInfo format
func (c *APIClient) parseV2rayNodeResponse(s *serverConfig) (*api.NodeInfo, error) {
	var (
		host          string
		header        json.RawMessage
		headers       map[string]string
		enableTLS     bool
		enableREALITY bool
		dest          string
		xVer          uint64
	)

	isVless := c.EnableVless || strings.EqualFold(c.NodeType, "Vless")
	if isVless {
		s.NetworkSettings = mergeNetworkSettings(s.NetworkSettings, s.VlessNetworkSettings)
	}
	dest = formatRealityDestination(s.VlessTlsSettings.Dest, s.VlessTlsSettings.Sni, s.VlessTlsSettings.ServerPort)
	if s.VlessTlsSettings.Xver != 0 {
		xVer = s.VlessTlsSettings.Xver
	} else {
		xVer = 0
	}

	realityConfig := api.REALITYConfig{
		Dest:             dest,
		ProxyProtocolVer: xVer,
		ServerNames:      []string{s.VlessTlsSettings.Sni},
		PrivateKey:       s.VlessTlsSettings.PrivateKey,
		ShortIds:         []string{s.VlessTlsSettings.ShortId},
	}

	switch s.Network {
	case "ws":
		host = networkHost(s.NetworkSettings)
	case "tcp":
		if s.NetworkSettings.Header != nil {
			header = *s.NetworkSettings.Header
		}
	case "httpupgrade", "splithttp", "xhttp":
		if s.NetworkSettings.Headers != nil {
			if err := json.Unmarshal(*s.NetworkSettings.Headers, &headers); err != nil {
				return nil, err
			}
			host = headers["Host"]
		}
		if s.NetworkSettings.Host != "" {
			host = s.NetworkSettings.Host
		}
	}

	switch s.Tls {
	case 0:
		enableTLS = false
		enableREALITY = false
	case 1:
		enableTLS = true
		enableREALITY = false
	case 2:
		enableTLS = true
		enableREALITY = true
	}

	// Create GeneralNodeInfo
	return &api.NodeInfo{
		NodeType:          c.NodeType,
		NodeID:            c.NodeID,
		Port:              uint32(s.ServerPort),
		AlterID:           0,
		TransportProtocol: s.Network,
		EnableTLS:         enableTLS,
		Path:              s.NetworkSettings.Path,
		Host:              host,
		Headers:           headers,
		EnableVless:       isVless,
		VlessFlow:         s.VlessFlow,
		Decryption:        s.Decryption,
		Mode:              s.NetworkSettings.Mode,
		Extra:             s.NetworkSettings.Extra,
		ServiceName:       s.NetworkSettings.ServiceName,
		Header:            header,
		EnableREALITY:     enableREALITY,
		REALITYConfig:     &realityConfig,
		NameServerConfig:  s.parseDNSConfig(),
	}, nil
}

func (s *serverConfig) parseDNSConfig() (nameServerList []*conf.NameServerConfig) {
	for i := range s.Routes {
		if s.Routes[i].Action == "dns" {
			nameServerList = append(nameServerList, &conf.NameServerConfig{
				Address: &conf.Address{Address: net.ParseAddress(s.Routes[i].ActionValue)},
				Domains: s.Routes[i].Match,
			})
		}
	}

	return
}
