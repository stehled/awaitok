package webui

import "time"

type Inbox struct {
	Items []Item
	Demo  bool
}

type Account struct{ ConnectionLabel, ConnectionID, ExternalAccountID, Destination string }

type Action struct {
	Item
	Account                               Account
	Hash, BlockedRule, CSRF, Confirmation string
	RequireConfirmation                   bool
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

type Editor struct {
	Path, Value, InputMode string
	JSON                   bool
	Options                []string
}
type Change struct{ Path, Before, After string }

type Operation struct {
	Item
	Connection, Delivery string
	Events               []AuditEvent
	Attempts             []Attempt
	CSRF                 string
	Changed, Purged      bool
	Next                 string
}

type AuditEvent struct {
	Event, Issuer, Subject, Hash, Contract, Config, Payload string
	Revision, At                                            int64
}

func (e AuditEvent) Timestamp() string { return time.UnixMilli(e.At).UTC().Format(time.RFC3339Nano) }

type Attempt struct {
	Timestamp, Outcome string
}
