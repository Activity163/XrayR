package api

import (
	"fmt"

	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"

	"github.com/XrayR-project/XrayR/internal/scrub"
)

// panelLogger is the logger resty is given in NewHTTPClient.
//
// resty logs by itself when it retries a request, and its default logger prints
// the complete request URL:
//
//	WARN RESTY Get "https://panel/api/v1/server/UniProxy/config?node_id=9&token=…": …, Attempt 1
//
// Because the adapter authenticates with a query parameter (see newV2board.New),
// that line used to write the panel token into journald on every network hiccup.
// Routing resty through this logger keeps the operational value of the message
// (operation, target host, transport failure, attempt) and drops the credential.
type panelLogger struct{}

// PanelLogger returns the redacting resty logger as an interface value.
func PanelLogger() resty.Logger { return panelLogger{} }

func (panelLogger) Warnf(format string, args ...any) {
	log.Warning("RESTY " + scrub.Text(fmt.Sprintf(format, args...)))
}

func (panelLogger) Errorf(format string, args ...any) {
	log.Error("RESTY " + scrub.Text(fmt.Sprintf(format, args...)))
}

func (panelLogger) Debugf(format string, args ...any) {
	log.Debug("RESTY " + scrub.Text(fmt.Sprintf(format, args...)))
}
