package webui

import (
	"awaitok/pkg/webhook"
	"cmp"
	"slices"
	"time"
)

type Entry struct {
	Item
	AccountID, Proposer, Issuer, Alias, Title string
	Preview                                   []Field
}

type Account struct{ ConnectionLabel, ConnectionID, ExternalAccountID, Destination string }

type Action struct {
	Removable    []webhook.File
	Files        []webhook.File
	CanReadFiles bool
	FilesExpired bool
	Item
	Account                               Account
	Hash, BlockedRule, CSRF, Confirmation string
	RequireConfirmation                   bool
	Title, Proposer, Issuer, Alias        string
	Invalid, Editing                      bool
	Errors                                []string
	Fields                                Field
	Raw                                   string
	Editors                               []Editor
	Changes                               []Change
}

type Item struct {
	ID, Type, Status  string
	Revision, Expires int64
}

func (i Item) Deadline() string { return time.UnixMilli(i.Expires).UTC().Format(time.RFC3339) }

func (i Item) Due() string { return time.UnixMilli(i.Expires).UTC().Format("2 Jan 2006, 15:04:05 UTC") }

type Editor struct {
	Path, Value, InputMode string
	Label, Hint, Error     string
	JSON                   bool
	Options                []string
}
type Change struct{ Path, Before, After string }

type Operation struct {
	Execution    string
	CanReadFiles bool
	FilesExpired bool
	Item
	Connection, Delivery string
	Events               []AuditEvent
	Attempts             []Attempt
	CSRF                 string
	Changed, Purged      bool
	Next                 string
}

type AuditEvent struct {
	Attempt                                                 bool
	Files                                                   []webhook.File
	Event, Issuer, Subject, Hash, Contract, Config, Payload string
	Revision, At                                            int64
}

func (e AuditEvent) Timestamp() string { return time.UnixMilli(e.At).UTC().Format(time.RFC3339Nano) }

// Timeline combines retained events and attempts without exposing history
// to operators with retry-only access.
func (o Operation) Timeline() []AuditEvent {
	events := slices.Clone(o.Events)
	for _, a := range o.Attempts {
		events = append(events, AuditEvent{Event: "Delivery · " + a.Outcome, At: a.At, Revision: o.Revision, Attempt: true})
	}
	slices.SortStableFunc(events, func(a, b AuditEvent) int { return cmp.Compare(a.At, b.At) })
	return events
}

type Attempt struct {
	At                 int64
	Timestamp, Outcome string
}

// PreviewType limits browser rendering to formats recognized at upload.
// Never infer a preview type from the proposer-supplied filename.
func PreviewType(kind string) string {
	switch kind {
	case "text/plain":
		return "text/plain; charset=utf-8"
	case "image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf":
		return kind
	}
	return ""
}

type Attachments struct {
	ActionID         string
	Revision         int64
	Files            []webhook.File
	CanRead, Expired bool
}

func (a Action) Attachments() Attachments {
	return Attachments{a.ID, a.Revision, a.Files, a.CanReadFiles, a.FilesExpired}
}

func (o Operation) Attachments(event AuditEvent) Attachments {
	return Attachments{o.ID, event.Revision, event.Files, o.CanReadFiles, o.FilesExpired}
}
