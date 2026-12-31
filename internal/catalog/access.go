package catalog

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

type Channel struct {
	Host, Listen, Audience string
	// The schema accepts these limits for MCP only.
	Requests        int `json:"max_concurrent_requests"`
	RequestsPerUser int `json:"max_concurrent_requests_per_user"`
}

const defaultRequests = 64

// perUserLimit returns the configured share of a total, or the default one.
func perUserLimit(limit, total, fraction int) (int, error) {
	if limit == 0 {
		return max(1, total/fraction), nil
	}
	if limit > total {
		return 0, fmt.Errorf("per-user limit exceeds the total")
	}
	return limit, nil
}

func (a Access) ReviewOrigin() string {
	if a.Demo {
		return "http://" + a.UI.Host
	}
	return "https://" + a.UI.Host
}

type Access struct {
	Demo       bool `json:"-"`
	Provider   string
	Issuer     string
	MCP, UI    Channel
	Keys       map[string]string
	PublicKeys map[string]*rsa.PublicKey `json:"-"`
}

// AssertionHeader also selects the authenticated session used for CSRF.
func (a Access) AssertionHeader() string {
	if a.Provider == "jwt" {
		return "X-AwaitOK-Assertion"
	}
	return "Cf-Access-Jwt-Assertion"
}

func (a *Access) validate() error {
	issuer, err := url.Parse(a.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil {
		return fmt.Errorf("invalid access issuer")
	}
	if a.MCP.Host == a.UI.Host {
		return fmt.Errorf("access hosts must differ")
	}
	if a.MCP.Audience == a.UI.Audience {
		return fmt.Errorf("access audiences must differ")
	}
	for _, channel := range []Channel{a.MCP, a.UI} {
		addr, err := netip.ParseAddrPort(channel.Listen)
		if err != nil || !addr.Addr().IsLoopback() {
			return fmt.Errorf("access listen address must be loopback IP:port")
		}
	}
	if a.MCP.Listen == a.UI.Listen && !strings.HasSuffix(a.MCP.Listen, ":0") {
		return fmt.Errorf("access listeners must differ")
	}
	a.MCP.RequestsPerUser, err = perUserLimit(a.MCP.RequestsPerUser, a.MCP.Requests, 4)
	if err != nil {
		return fmt.Errorf("access.mcp.max_concurrent_requests_per_user: %w", err)
	}
	a.PublicKeys = make(map[string]*rsa.PublicKey)
	for id, encoded := range a.Keys {
		der, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return fmt.Errorf("invalid access key %q", id)
		}
		key, err := x509.ParsePKCS1PublicKey(der)
		if err != nil || key.N.BitLen() < 2048 {
			return fmt.Errorf("invalid access RSA key %q", id)
		}
		a.PublicKeys[id] = key
	}
	return nil
}

func (d *Deployment) Allows(p Principal, a Action, permission string) bool {
	for _, role := range a.Grants[permission] {
		if slices.Contains(d.Roles[role], p) {
			return true
		}
	}
	return false
}
