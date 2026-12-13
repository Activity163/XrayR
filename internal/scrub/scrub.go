// Package scrub removes credentials from text that is about to be logged.
//
// It deliberately depends on nothing but the standard library: the api package
// needs it, and the panel service imports api, so anything that depends back on
// panel (like internal/redact) would create an import cycle.
package scrub

import (
	"net/url"
	"regexp"
	"strings"
)

// Mask replaces a credential value.
const Mask = "***REDACTED***"

var (
	// urlPattern matches an absolute URL up to the first character that cannot
	// appear in one unencoded, so the whole request line of a transport error is
	// covered while trailing punctuation stays intact.
	urlPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s"'<>\\]+`)

	// credentialPattern catches key/value pairs that are not inside a URL: shell
	// assignments (ApiKey=abc), struct dumps (password: abc), JSON
	// ({"token": "abc"}) and auth headers (Authorization: Bearer abc). The quotes
	// around a key and a value are optional and stay in the output so the redacted
	// text remains parseable.
	credentialPattern = regexp.MustCompile(`(?i)\b(token|api_?key|access_?token|secret|password|authorization|private_?key)\b(["']?\s*[=:]\s*)((?:bearer|basic)\s+)?["']?([^&\s"'<>,;}]+)`)
)

// URL removes the query string and user information from a URL. A value that is
// not a URL loses everything after its first '?', which is what a caller holding
// a raw request target needs.
func URL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		if index := strings.IndexByte(value, '?'); index >= 0 {
			return value[:index]
		}
		return value
	}
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.User = nil
	return parsed.String()
}

// Text scrubs every URL and credential-looking key/value pair in an arbitrary
// string, so a log line, an error or a third-party library's message can be
// emitted without leaking a panel token.
func Text(value string) string {
	if value == "" {
		return value
	}
	value = urlPattern.ReplaceAllStringFunc(value, URL)
	return credentialPattern.ReplaceAllString(value, "${1}${2}${3}"+Mask)
}
