# Configuration

XrayR supports versioned configuration. New files should start with:

```yaml
ConfigVersion: 1
```

Four templates are provided:

- `release/config/config.template.yml`: the commented template the installer writes to `/etc/XrayR/config.yml`;
- `release/config/config.minimal.yml`: required fields only;
- `release/config/config.yml.example`: common options;
- `release/config/config.full.yml`: all advanced options.

Use `XrayR config check` after every edit. Unknown keys are rejected so spelling mistakes do not silently disappear. Legacy unversioned files remain supported and can be upgraded with `config migrate`.

## Terminal configuration UI

Run `XrayR config init -c /etc/XrayR/config.yml` to create a new configuration or edit an existing one. The UI maps directly to the complete Go configuration model rather than a reduced template, including global settings and multiple nodes.

Fields are displayed conditionally:

- panel selection controls the available node protocols;
- VLESS flow appears only for VLESS or V2ray with VLESS enabled. It is ignored for Xboard, where the flow comes from the node in the panel, and is empty by default;
- certificate fields change between none, existing files and ACME modes;
- local REALITY fields are hidden when panel-supplied REALITY is selected;
- fallback entries are available only for Trojan and VLESS;
- Redis, automatic speed limiting, diagnostics and cache details appear only when enabled.

The final review runs the same `config.Validate` rules used at startup. Static errors block saving. Doctor failures may be overridden only after an explicit confirmation, which supports deliberately saving an offline deployment.

Secrets shown by `config show` and the configuration UI are replaced by `***REDACTED***`. This includes API keys, Redis passwords, REALITY private keys and DNS provider environment values.

## Panel token transport

Every panel request carries the node's API key. By default it travels in the
`token` query parameter, which is what every Xboard build has ever read.

A credential in a query string is a credential in every URL that is written down:
resty logs the full request URL when it retries (the message is redacted since
1.3, but the line only exists because the token is in the URL), and a panel
reachable through a reverse proxy or a CDN leaves the request line in its access
log.

Set `ApiConfig.TokenInHeader: true` to send the key as `X-Node-Token` instead.
Xboard prefers that header and still accepts the query parameter, so the panel
has to be upgraded first:

```yaml
Nodes:
  - PanelType: "Xboard"
    ApiConfig:
      ApiHost: "https://panel.example.com"
      ApiKey: "the node key from the panel"
      NodeID: 1
      NodeType: Vless
      TokenInHeader: true
```

Order of operations: update the panel, confirm `GET /api/v1/server/UniProxy/config`
still answers for one node, then set `TokenInHeader: true` on the nodes that point
at it. Flipping it first makes the node fail authentication, and it keeps serving
from its last snapshot until the panel is updated.
