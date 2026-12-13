package redact

import (
	"github.com/XrayR-project/XrayR/internal/scrub"
	"github.com/XrayR-project/XrayR/panel"
)

const Mask = scrub.Mask

// URL removes query parameters and user information from a URL. The primitive
// lives in internal/scrub so that the api package can use it without importing
// panel through this package.
func URL(value string) string { return scrub.URL(value) }

// Text scrubs credentials from an arbitrary string before it is logged.
func Text(value string) string { return scrub.Text(value) }

// Config returns a deep-enough copy suitable for display and status endpoints.
func Config(source *panel.Config) *panel.Config {
	if source == nil {
		return nil
	}
	copyConfig := *source
	copyConfig.NodesConfig = make([]*panel.NodesConfig, len(source.NodesConfig))
	for i, sourceNode := range source.NodesConfig {
		if sourceNode == nil {
			continue
		}
		node := *sourceNode
		if sourceNode.ApiConfig != nil {
			apiConfig := *sourceNode.ApiConfig
			if apiConfig.Key != "" {
				apiConfig.Key = Mask
			}
			apiConfig.APIHost = URL(apiConfig.APIHost)
			node.ApiConfig = &apiConfig
		}
		if sourceNode.ControllerConfig != nil {
			controllerConfig := *sourceNode.ControllerConfig
			if sourceNode.ControllerConfig.GlobalDeviceLimitConfig != nil {
				global := *sourceNode.ControllerConfig.GlobalDeviceLimitConfig
				if global.RedisPassword != "" {
					global.RedisPassword = Mask
				}
				controllerConfig.GlobalDeviceLimitConfig = &global
			}
			if sourceNode.ControllerConfig.REALITYConfigs != nil {
				reality := *sourceNode.ControllerConfig.REALITYConfigs
				if reality.PrivateKey != "" {
					reality.PrivateKey = Mask
				}
				controllerConfig.REALITYConfigs = &reality
			}
			if sourceNode.ControllerConfig.CertConfig != nil {
				cert := *sourceNode.ControllerConfig.CertConfig
				if cert.DNSEnv != nil {
					cert.DNSEnv = make(map[string]string, len(cert.DNSEnv))
					for key := range sourceNode.ControllerConfig.CertConfig.DNSEnv {
						cert.DNSEnv[key] = Mask
					}
				}
				controllerConfig.CertConfig = &cert
			}
			node.ControllerConfig = &controllerConfig
		}
		copyConfig.NodesConfig[i] = &node
	}
	return &copyConfig
}
