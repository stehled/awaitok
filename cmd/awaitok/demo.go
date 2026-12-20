package main

import (
	"awaitok/examples/local/executor"
	"awaitok/internal/catalog"
	"awaitok/internal/proposal"
	"awaitok/pkg/webhook"
	"bytes"
	"context"
	"crypto/mldsa"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// Only the isolated Compose service publishes these ports to host loopback.
// Never read the operator's deployment, DSN, key paths or database.
func demo(container bool) error {
	dir, err := os.MkdirTemp("", "awaitok-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = catalog.Init(dir); err != nil {
		return err
	}
	receiver, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer receiver.Close()
	target := "http://" + receiver.Addr().String() + "/notes"
	path := filepath.Join(dir, "deployment.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fixture map[string]any
	if err = json.Unmarshal(data, &fixture); err != nil {
		return err
	}
	fixture["connections"].(map[string]any)["local"].(map[string]any)["destination"] = target
	fixture["actions"].([]any)[0].(map[string]any)["rules"] = json.RawMessage(`[
 {"id":"demo-allow","decision":"approve","role":"operator","conditions":[{"path":"/title","op":"eq","value":"Automatic demo"}]},
 {"id":"demo-deny","decision":"reject","conditions":[{"path":"/title","op":"eq","value":"Reserved"}]}]`)
	data, err = json.Marshal(fixture)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		return err
	}
	d, err := catalog.Load(path)
	if err != nil {
		return err
	}
	if len(d.Connections) != 1 || d.Connections["local"].Destination != target || len(d.Actions) != 1 || len(d.Actions[0].Rules) != 2 {
		return errors.New("invalid demo fixture")
	}
	d.Access.Demo = true
	d.Access.MCP.Host = "localhost:8080"
	d.Access.UI.Host = "localhost:8081"
	key, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		return err
	}
	notes, err := executor.Open(":memory:", webhook.Verifier{TargetURI: target, Profile: webhook.MLDSA44, Keys: map[string]*mldsa.PublicKey{"local": key.PublicKey()}}, executor.Binding{ConnectionID: "local", AccountID: "test", Operations: []string{"note.create"}, Auth: webhook.Credential{Mode: "signature"}})
	if err != nil {
		return err
	}
	defer notes.Close()
	store, err := proposal.Open(filepath.Join(dir, "demo.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	if err = store.ConfigureRetention(d); err != nil {
		return err
	}
	bind := "127.0.0.1"
	if container {
		bind = "0.0.0.0"
	}
	agent, err := net.Listen("tcp", bind+":8080")
	if err != nil {
		return err
	}
	defer agent.Close()
	ui, err := net.Listen("tcp", bind+":8081")
	if err != nil {
		return err
	}
	defer ui.Close()
	verify := func(r *http.Request) (catalog.Principal, error) { return d.Roles["operator"][0], nil }
	api := mcpRouter()
	api.Handle("/mcp", proposal.Handler(d, store, nil, verify))
	web := http.NewServeMux()
	review, err := proposal.Review(d, store, verify)
	if err != nil {
		return err
	}
	web.Handle("/", review)
	web.HandleFunc("POST /demo/sample", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != d.Access.ReviewOrigin() {
			http.Error(w, "forbidden", 403)
			return
		}
		if err := sample("Review this note"); err != nil {
			http.Error(w, "sample unavailable", 500)
			return
		}
		http.Redirect(w, r, "/", 303)
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	results := make(chan error, 4)
	for listener, handler := range map[net.Listener]http.Handler{agent: demoHost(d.Access.MCP.Host, api), ui: demoHost(d.Access.UI.Host, web), receiver: notes} {
		srv := &http.Server{Handler: handler, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 15 * time.Second}
		defer srv.Close()
		go func() { results <- srv.Serve(listener) }()
	}
	for _, title := range []string{"Review this note", "Automatic demo", "Reserved"} {
		if err = sample(title); err != nil {
			return err
		}
	}
	signer := webhook.Signer{Profile: webhook.MLDSA44, MLDSAKey: key, MLDSAKeyID: "local"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		results <- store.Deliver(ctx, ctx, d, map[string]webhook.Signer{webhook.MLDSA44: signer})
	}()
	fmt.Println("Disposable demo: http://localhost:8081/ and http://localhost:8080/mcp")
	select {
	case <-ctx.Done():
	case err = <-results:
	}
	stop()
	<-done
	return err
}
func demoHost(host string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origins := r.Header.Values("Origin")
		if r.Host != host || len(origins) > 1 || len(origins) == 1 && origins[0] != "http://"+host {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		next.ServeHTTP(w, r)
	})
}
func sample(title string) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "propose_note_create", "arguments": map[string]any{"connection": "local", "payload": map[string]string{"title": title, "content": "Only the local test executor receives this note."}}}})
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", "http://127.0.0.1:8080/mcp", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Host = "localhost:8080"
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var reply struct{ Result *struct{ IsError bool } }
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&reply) != nil || reply.Result == nil || reply.Result.IsError {
		return errors.New("sample failed")
	}
	return nil
}
