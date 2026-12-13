package api

import (
	"bufio"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"

	"github.com/XrayR-project/XrayR/internal/scrub"
)

// NewHTTPClient builds the resty client shared by every panel adapter: a bounded
// timeout, three retries and a transport-error logger. Adapters add their own
// credentials, headers and per-request options on top; the base URL is taken from
// the API configuration.
func NewHTTPClient(apiConfig *Config) *resty.Client {
	client := resty.New()
	client.SetRetryCount(3)
	// resty logs the complete request URL on every retry, and adapters put the
	// panel token in the query string, so the default logger writes a credential
	// into the log of any node that hits a network hiccup. Route its messages
	// through the redacting logger instead.
	client.SetLogger(panelLogger{})
	if apiConfig.Timeout > 0 {
		client.SetTimeout(time.Duration(apiConfig.Timeout) * time.Second)
	} else {
		client.SetTimeout(5 * time.Second)
	}
	client.OnError(func(req *resty.Request, err error) {
		var responseErr *resty.ResponseError
		if errors.As(err, &responseErr) {
			// responseErr.Response holds the last response from the server and
			// responseErr.Err the original transport error, which resty formats
			// with the full request URL.
			log.Print(scrub.Text(responseErr.Err.Error()))
		}
	})
	client.SetBaseURL(apiConfig.APIHost)
	return client
}

// ReadLocalRuleList loads an operator-provided audit rule file: one regular
// expression per line, blank lines and '#' comments ignored.
//
// An unreadable file or an unparsable line is reported and skipped. Neither may
// terminate the process, because this runs during adapter construction and a
// typo in a local file must not take the whole node down.
func ReadLocalRuleList(path string) []DetectRule {
	rules := make([]DetectRule, 0)
	if path == "" {
		return rules
	}

	file, err := os.Open(path)
	if err != nil {
		log.Printf("Failed to open local rule list %s: %s", path, err)
		return rules
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			log.Printf("Error when closing rule list %s: %s", path, closeErr)
		}
	}()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rules = AppendRule(rules, -1, line)
	}
	if err := scanner.Err(); err != nil {
		log.Printf("Error while reading rule list %s: %s", path, err)
	}
	return rules
}

// NodeStateHeader and NodeStateDisabled form the panel's "node disabled" signal.
// Xboard answers config/user requests for a switched-off node with HTTP 410 and
// this header; both must be present, so an unrelated 410 from a proxy or CDN is
// never mistaken for it.
const (
	NodeStateHeader   = "X-Node-State"
	NodeStateDisabled = "disabled"
	// NodeStateAbsent marks a 404 whose cause is "this node does not exist". The
	// header is what distinguishes it from a 404 produced by a proxy or a wrong
	// path, which must keep the node running on its snapshot like any other
	// panel outage.
	NodeStateAbsent = "absent"

	// NodeTokenHeader carries the panel token when ApiConfig.TokenInHeader is
	// enabled. Xboard prefers it over the token query parameter, so the
	// credential never enters a URL and therefore never reaches an access log, a
	// reverse proxy or a CDN.
	NodeTokenHeader = "X-Node-Token"
)

// IsNodeDisabledResponse reports whether res is the panel's "node disabled" signal.
func IsNodeDisabledResponse(res *resty.Response) bool {
	return res != nil &&
		res.StatusCode() == http.StatusGone &&
		strings.EqualFold(strings.TrimSpace(res.Header().Get(NodeStateHeader)), NodeStateDisabled)
}

// IsNodeRemovedResponse reports whether res is the panel's "node deleted" signal.
func IsNodeRemovedResponse(res *resty.Response) bool {
	return res != nil &&
		res.StatusCode() == http.StatusNotFound &&
		strings.EqualFold(strings.TrimSpace(res.Header().Get(NodeStateHeader)), NodeStateAbsent)
}

// NodeDisabledError wraps ErrNodeDisabled in an APIError so it is both
// classified for metrics and matchable with errors.Is(err, ErrNodeDisabled).
func NodeDisabledError(path, panel string, nodeID int) error {
	return &APIError{Kind: ErrorNodeDisabled, Operation: path, Panel: panel, NodeID: nodeID, StatusCode: http.StatusGone, Err: ErrNodeDisabled}
}

// NodeRemovedError wraps ErrNodeRemoved the same way.
func NodeRemovedError(path, panel string, nodeID int) error {
	return &APIError{Kind: ErrorNodeRemoved, Operation: path, Panel: panel, NodeID: nodeID, StatusCode: http.StatusNotFound, Err: ErrNodeRemoved}
}

// CheckResponse validates the transport-level outcome of a panel request before
// the adapter inspects the response body.
func CheckResponse(res *resty.Response, path, panel string, nodeID int, err error) error {
	statusCode := 0
	if res != nil {
		statusCode = res.StatusCode()
	}
	if err != nil || statusCode >= 400 {
		return ClassifyError(path, panel, nodeID, statusCode, err)
	}
	return nil
}
