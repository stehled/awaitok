package catalog

import (
	"awaitok/pkg/webhook"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

type Connection struct {
	ExecutorAuth       ExecutorAuth `json:"executor_auth,omitzero"`
	Files              FileLimits   `json:"files,omitzero"`
	Label, Destination string
	ExternalAccountID  string `json:"external_account_id"`
	SignatureProfile   string `json:"signature_profile"`
	Auth               ConnectionAuth
	Grants             map[string][]string
}

type ConnectionAuth = webhook.Credential

func (d *Deployment) validateConnections() error {
	for id, c := range d.Connections {
		target, err := url.Parse(c.Destination)
		if err != nil || target.Hostname() == "" || target.User != nil || strings.ContainsAny(c.Destination, "?#") {
			return fmt.Errorf("connection %s: invalid destination", id)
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
