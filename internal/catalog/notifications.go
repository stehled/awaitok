package catalog

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Single-pass literal substitution only. No template language or execution.
var placeholder = regexp.MustCompile(`{{\.(Event|ActionID|Type|ReviewURL|ExpiresAt)}}`)

type Notification struct {
	Proposer              *Principal
	Connections           []string
	Templates             map[string]string
	MaxAttempts           int `json:"max_attempts"`
	InitialBackoffSeconds int `json:"initial_backoff_seconds"`
	MaxBackoffSeconds     int `json:"max_backoff_seconds"`
	TimeoutSeconds        int `json:"timeout_seconds"`
	Provider              string
	URLFile               string `json:"url_file"`
	URL                   string `json:"-"`
	Events                []string
	Mode                  string
	Types                 []string
}

func (d *Deployment) validateNotifications() error {
	var types []string
	for _, a := range d.Actions {
		types = append(types, a.Type)
	}
	for name, n := range d.Notifications {
		if n.Provider != "webhook" && (n.Proposer != nil || len(n.Connections) > 0) {
			return fmt.Errorf("notification %s: proposer and connection filters require webhook", name)
		}
		for _, id := range n.Connections {
			if _, ok := d.Connections[id]; !ok {
				return fmt.Errorf("notification %s: unknown connection", name)
			}
		}
		if n.Mode == "update" && n.Provider != "discord" {
			return fmt.Errorf("notification %s: update requires discord", name)
		}
		if n.Types == nil {
			n.Types = types
		}
		for _, kind := range n.Types {
			if !slices.Contains(types, kind) {
				return fmt.Errorf("notification %s: unknown action type", name)
			}
		}
		for _, value := range n.Templates {
			if strings.ContainsAny(placeholder.ReplaceAllString(value, ""), "{}") {
				return fmt.Errorf("notification %s: unsupported placeholder", name)
			}
		}
		raw, err := os.ReadFile(n.URLFile)
		if err != nil {
			return fmt.Errorf("notification %s: cannot read URL file", name)
		}
		n.URL = strings.TrimSpace(string(raw))
		u, err := url.Parse(n.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(n.URL, "#") || !(u.Scheme == "https" || u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) {
			return fmt.Errorf("notification %s: invalid destination", name)
		}
		if n.Events == nil {
			n.Events = []string{"action.pending", "action.blocked", "delivery.exhausted", "delivery.suspended"}
		}
		if n.MaxAttempts == 0 {
			n.MaxAttempts = 5
		}
		if n.InitialBackoffSeconds == 0 {
			n.InitialBackoffSeconds = 1
		}
		if n.MaxBackoffSeconds == 0 {
			n.MaxBackoffSeconds = 60
		}
		if n.TimeoutSeconds == 0 {
			n.TimeoutSeconds = 5
		}
		d.Notifications[name] = n
	}
	return nil
}
