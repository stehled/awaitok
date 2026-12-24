package main

import (
	"awaitok/pkg/webhook"
	"context"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A closed simulation. Never open production configuration or accept URLs.
func playground(mode string, out io.Writer) error {
	switch mode {
	case "success", "files", "soft_fail", "hard_fail", "timeout":
	default:
		return errUsage
	}
	signer, err := conformanceSigner(webhook.MLDSA44)
	if err != nil {
		return err
	}
	const target = "http://127.0.0.1/playground"
	v := webhook.Verifier{Profile: signer.Profile, TargetURI: target, Keys: map[string]*mldsa.PublicKey{signer.MLDSAKeyID: signer.MLDSAKey.PublicKey()}}
	now := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env := webhook.Envelope{ActionID: uuid.NewString(), Revision: 1, Type: "demo.run", ConnectionID: "demo", Destination: target, AuthMode: "signature", SignatureProfile: signer.Profile, Payload: json.RawMessage(`{"title":"Local sample"}`)}
	var access webhook.FileAccess
	var origin string
	if mode == "files" {
		const content = "Hello from AwaitOK"
		access = webhook.FileAccess{Token: "akd_" + strings.Repeat("a", 43), Expires: now.Unix() + 60}
		file := webhook.File{ID: uuid.NewString(), Filename: "hello.txt", ContentType: "text/plain", Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content)))}
		env.Files = []webhook.File{file}
		env.Payload, _ = json.Marshal(map[string]string{"attachment": file.ID})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/v1/actions/"+env.ActionID+"/revisions/1/files/"+file.ID || r.Header.Get("Authorization") != "Bearer "+access.Token {
				w.WriteHeader(403)
				return
			}
			_, _ = fmt.Fprint(w, content)
		}))
		defer server.Close()
		origin = server.URL
	}
	body, err := json.Marshal(env)
	if err != nil {
		return err
	}
	id := "ake_" + strings.Repeat("b", 43)
	grant := webhook.ResultAccess{Token: "akr_" + strings.Repeat("c", 43), Expires: now.Unix() + 60}
	receipts := map[string]string{}
	effects := 0
	for attempt := 1; attempt <= 2; attempt++ {
		req, err := signer.NewDeliveryRequest(ctx, target, env.ActionID+".1", body, now, access, id, grant)
		if err != nil {
			return err
		}
		got, key, err := v.Verify(req)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "attempt=%d key=%s signature=verified\n", attempt, key)
		if prior, ok := receipts[got.ExecutionID]; ok {
			if prior != got.ContentDigest {
				return fmt.Errorf("conflicting receipt")
			}
			_, _ = fmt.Fprintln(out, "duplicate=true HTTP 200")
		} else {
			receipts[got.ExecutionID] = got.ContentDigest
			for _, file := range got.Files {
				if err := got.Download(ctx, origin, file.ID, io.Discard); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(out, "download=%d sha256=verified\n", file.Size)
			}
			if mode != "hard_fail" && (mode != "soft_fail" || attempt > 1) {
				effects++
			}
			if mode == "timeout" && attempt == 1 {
				_, _ = fmt.Fprintln(out, "simulated timeout after commit")
				continue
			}
			_, _ = fmt.Fprintln(out, "HTTP 201")
		}
		outcome := "succeeded"
		if mode == "hard_fail" || mode == "soft_fail" && attempt == 1 {
			outcome = mode
		}
		callback, err := got.NewBearerResultRequest(ctx, "https://results.invalid/v1/results/demo", outcome, time.Now())
		if err != nil {
			return err
		}
		if err = callback.Body.Close(); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "simulated callback=%s effects=%d\n", outcome, effects)
		if outcome != "soft_fail" {
			return nil
		}
		id = "ake_" + strings.Repeat("d", 43)
		grant.Token = "akr_" + strings.Repeat("e", 43)
	}
	return fmt.Errorf("simulation incomplete")
}
