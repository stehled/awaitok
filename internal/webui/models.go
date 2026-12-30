package webui

import (
	"awaitok/pkg/webhook"
	"cmp"
	"slices"
	"strings"
	"time"
)

type HistoryStep struct{ ID, Name, Type, Account, State string }

func (e Entry) SubmittedAt() string {
	return time.UnixMilli(e.Submitted).UTC().Format("2 Jan 2006, 15:04 UTC")
}

type Entry struct {
	Step      string
	Submitted int64
	Steps     []HistoryStep
	Completed int
	Item
	AccountID, Proposer, Issuer, Alias, Title string
	Execution                                 string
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
	Presets                               []Preset
	Raw                                   string
	Editors                               []Editor
	Changes                               []Change
}

// Preset is a field filled by AwaitOK rather than the proposer. Preview is
// the URL of its isolated rendering, or empty for ordinary values.
type Preset struct {
	Field
	Preview string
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
	Output      []Field
	OutputFiles Attachments
	// Execution extends the delivery state once the executor reports a result.
	Execution      string
	ReportsResults bool
	// Audited is false for operators who may only retry deliveries.
	Audited      bool
	CanReadFiles bool
	FilesExpired bool
	Item
	Connection, Delivery string
	Events               []AuditEvent
	Attempts             []Attempt
	CSRF                 string
	Changed, Purged      bool
	// Stale marks an open action that configuration drift made undecidable.
	Stale bool
	Next  string
}

type AuditEvent struct {
	Message                                                        string
	Attempt                                                        bool
	Files                                                          []webhook.File
	Event, Issuer, Subject, Alias, Hash, Contract, Config, Payload string
	Revision, At                                                   int64
}

func (e AuditEvent) Timestamp() string { return time.UnixMilli(e.At).UTC().Format(time.RFC3339Nano) }

// Label keeps delivery and confirmed execution apart in the timeline.
func (e AuditEvent) Label() string {
	switch e.Event {
	case "resumed":
		return "delivery retried"
	case "execution_succeeded":
		return "executed"
	case "execution_failed":
		return "execution failed"
	case "execution_soft_fail":
		return "execution failed without effect"
	case "execution_overdue":
		return "execution result overdue"
	}
	return e.Event
}

// Message returns the executor's note on the latest reported result. It may
// quote the payload, so it is loaded only with the audit trail.
func (o Operation) Message() string {
	for _, e := range slices.Backward(o.Events) {
		switch e.Event {
		case "execution_succeeded", "execution_failed", "execution_soft_fail":
			return e.Message
		}
	}
	return ""
}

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

type WorkflowPage struct {
	Item
	Title, Owner, Issuer, Alias, CSRF, Hash, Editing, Confirmation string
	Confirm, CanManage, CanResume                                  bool
	Steps                                                          []WorkflowStepPage
	Events                                                         []AuditEvent
}
type VariableEditor struct {
	Path           string
	Parts, Options []BindingPart
}

type WorkflowStepPage struct {
	RequestedOutputs              []string
	Checkpoint, ConfirmCheckpoint bool
	Proof, Confirmation, Digest   string
	Deadline                      Item
	Variables                     []VariableEditor
	Name, State, Problem          string
	Depends                       []string
	Bindings                      []BindingPreview
	CanEdit                       bool
	CanAddCheckpoint              bool
	CanRemoveCheckpoint           bool
	Action                        Action
}

type BindingPreview struct {
	Path      string
	Parts     []BindingPart
	EditParts []BindingPart
	Files     bool
}

func (b BindingPart) Label() string { return b.Step + "." + strings.TrimPrefix(b.Path, "/") }

type BindingPart struct {
	Literal, Step, Account, Path, Type string
}
