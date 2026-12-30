package catalog

import (
	"awaitok/pkg/webhook"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

type DeliveryPolicy struct {
	Parallel int `json:"max_in_flight"`
	Failures int `json:"failure_threshold"`
	Cooldown int `json:"cooldown_seconds"`
}
type Connection struct {
	ResultTimeout      int64 `json:"result_timeout_seconds,omitempty"`
	ResultTokenTTL     int64 `json:"result_token_ttl_seconds"`
	Delivery           DeliveryPolicy
	ResultURL          string       `json:"result_url"`
	ExecutorAuth       ExecutorAuth `json:"executor_auth,omitzero"`
	Files              FileLimits   `json:"files,omitzero"`
	Label, Destination string
	ExternalAccountID  string `json:"external_account_id"`
	SignatureProfile   string `json:"signature_profile"`
	Auth               ConnectionAuth
	Grants             map[string][]string
	// Presets are keyed by Action type, then by field path.
	Presets map[string]map[string]Preset `json:"presets,omitempty"`
}

type ConnectionAuth = webhook.Credential

func (d *Deployment) validateConnections() error {
	policies := map[string]DeliveryPolicy{}
	if d.ResultListen != "" {
		addr, err := netip.ParseAddrPort(d.ResultListen)
		if err != nil || addr.Port() == 0 {
			return fmt.Errorf("invalid result listener")
		}
	}
	for id, c := range d.Connections {
		if c.ResultURL != "" {
			u, err := url.Parse(c.ResultURL)
			if err != nil || u.Hostname() == "" || u.User != nil || c.ResultURL != "https://"+u.Host+"/v1/results/"+id || d.ResultListen == "" || (c.ExecutorAuth.Mode != "signature" && c.ExecutorAuth.Mode != "bearer") {
				return fmt.Errorf("invalid result URL or executor authentication")
			}
		}
		if c.ResultURL != "" && c.ExecutorAuth.Mode == "bearer" {
			if d.RequireSignedResults {
				return fmt.Errorf("connection %s: signed results required", id)
			}
			if c.ResultTokenTTL == 0 {
				c.ResultTokenTTL = 3600
			}
		} else if c.ResultTokenTTL != 0 {
			return fmt.Errorf("connection %s: result token TTL requires bearer results", id)
		}
		if c.ResultTimeout > 0 && c.ExecutorAuth.Mode == "bearer" && c.ResultTimeout >= c.ResultTokenTTL {
			return fmt.Errorf("connection %s: result timeout must precede token expiry", id)
		}
		if c.Delivery.Parallel == 0 {
			c.Delivery.Parallel = 1
		}
		if c.Delivery.Cooldown == 0 {
			c.Delivery.Cooldown = 30
		}
		if prior, ok := policies[c.Destination]; ok && prior != c.Delivery {
			return fmt.Errorf("conflicting destination delivery policies")
		}
		policies[c.Destination] = c.Delivery
		d.Connections[id] = c
		target, err := url.Parse(c.Destination)
		if err != nil || target.Hostname() == "" || target.User != nil || strings.ContainsAny(c.Destination, "?#") {
			return fmt.Errorf("connection %s: invalid destination", id)
		}
		if c.ResultURL != "" && c.ExecutorAuth.Mode == "bearer" && target.Scheme != "https" {
			addr, err := netip.ParseAddr(target.Hostname())
			if err != nil || !addr.IsLoopback() {
				return fmt.Errorf("connection %s: bearer results require HTTPS delivery", id)
			}
		}
		if c.Auth.Mode == "api_key" && !webhook.SafeKeyHeader(c.Auth.Header) {
			return fmt.Errorf("connection %s: unsafe API key header", id)
		}
		for _, roles := range c.Grants {
			for _, role := range roles {
				if _, ok := d.Roles[role]; !ok {
					return fmt.Errorf("connection %s: unknown role %q", id, role)
				}
			}
		}
	}
	for _, a := range d.Actions {
		for _, id := range a.Connections {
			if _, ok := d.Connections[id]; !ok {
				return fmt.Errorf("%s: unknown connection %q", a.Type, id)
			}
		}
	}
	return nil
}

// AllowsConnection checks only the Connection grant. The Action grant is independent.
func (d *Deployment) AllowsConnection(p Principal, a Action, id, permission string) bool {
	if !slices.Contains(a.Connections, id) {
		return false
	}
	for _, role := range d.Connections[id].Grants[permission] {
		if slices.Contains(d.Roles[role], p) {
			return true
		}
	}
	return false
}
