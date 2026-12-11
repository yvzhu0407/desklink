package handoff

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

type Kind string

const (
	KindURL  Kind = "url"
	KindFile Kind = "file"
	KindApp  Kind = "app"
)

type Payload struct {
	Kind      Kind   `json:"kind"`
	URL       string `json:"url,omitempty"`
	Title     string `json:"title,omitempty"`
	AppName   string `json:"appName,omitempty"`
	BundleID  string `json:"bundleId,omitempty"`
	FileName  string `json:"fileName,omitempty"`
	FileToken string `json:"fileToken,omitempty"`
	FileSize  int64  `json:"fileSize,omitempty"`
	LocalPath string `json:"-"`
}

// ExtractLocalhostPort checks if rawURL points to localhost / 127.0.0.1 / [::1]
// and returns (rewrittenURLForClient, port, isLocalhost).
func ExtractLocalhostPort(rawURL string) (string, int, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return rawURL, 0, false
	}
	host := strings.ToLower(u.Hostname())
	if host != "localhost" && host != "127.0.0.1" && host != "::1" && host != "0.0.0.0" {
		return rawURL, 0, false
	}
	portStr := u.Port()
	if portStr == "" {
		if u.Scheme == "https" {
			return rawURL, 443, true
		}
		return rawURL, 80, true
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return rawURL, 0, false
	}
	if host == "0.0.0.0" || host == "::1" || host == "127.0.0.1" {
		u.Host = net.JoinHostPort("localhost", portStr)
		return u.String(), port, true
	}
	return rawURL, port, true
}
