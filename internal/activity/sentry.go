package activity

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Reporter struct {
	endpoint, key, release string
	mu                     sync.RWMutex
	closed                 bool
	events                 chan report
	done                   chan struct{}
}

var publicKey = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var projectPath = regexp.MustCompile(`^(/[a-zA-Z0-9_-]+)*/[0-9]+$`)

func NewReporter(dsn, version string) (*Reporter, error) {
	if dsn == "" {
		return nil, nil
	}
	invalid := errors.New("invalid SENTRY_DSN")
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || !publicKey.MatchString(u.User.Username()) || !projectPath.MatchString(u.Path) || u.RawPath != "" || strings.ContainsAny(dsn, "?#") {
		return nil, invalid
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return nil, invalid
		}
	}
	key := u.User.Username()
	u.User = nil
	i := strings.LastIndexByte(u.Path, '/')
	u.Path = u.Path[:i] + "/api" + u.Path[i:] + "/envelope/"
	if !releaseVersion.MatchString(version) {
		version = "dev"
	}
	r := &Reporter{endpoint: u.String(), key: key, release: "awaitok@" + version, events: make(chan report, 16), done: make(chan struct{})}
	go r.send()
	return r, nil
}

var releaseVersion = regexp.MustCompile(`^[a-zA-Z0-9._+-]{1,64}$`)

type report struct {
	component, message string
	at                 time.Time
}

// Report only fixed categories. Never serialize a log record, panic or error.
func (r *Reporter) Failure(component string) { r.enqueue(component, "unexpected failure") }
func (r *Reporter) Panic(component string)   { r.enqueue(component, "recovered panic") }

func (r *Reporter) enqueue(component, message string) {
	if r == nil {
		return
	}
	switch component {
	case "service", "proposal", "mcp", "review", "delivery", "notification", "retention":
	default:
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return
	}
	select {
	case r.events <- report{component, message, time.Now().UTC()}:
	default:
	}
}

// Close tolerates late requests after the HTTP drain deadline.
func (r *Reporter) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	close(r.events)
	r.mu.Unlock()
	select {
	case <-r.done:
	case <-time.After(500 * time.Millisecond):
	}
}

func (r *Reporter) send() {
	defer close(r.done)
	transport := &http.Transport{DisableKeepAlives: true}
	client := http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for e := range r.events {
		id := strings.ReplaceAll(uuid.NewString(), "-", "")
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		enc.Encode(map[string]string{"event_id": id})
		enc.Encode(map[string]string{"type": "event"})
		enc.Encode(map[string]any{
			"event_id": id, "timestamp": e.at, "level": "error", "platform": "go", "release": r.release,
			"message": e.message, "tags": map[string]string{"component": e.component},
		})
		req, err := http.NewRequest(http.MethodPost, r.endpoint, &body)
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/x-sentry-envelope")
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+r.key)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}
}
