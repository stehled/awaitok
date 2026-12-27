package webhook_test

import (
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run from check-toolkit after compiling TypeScript. Both clients receive
// a signed delivery and talk to the same TLS receiver as the Go client.
func testNativeClient(t *testing.T, lang string, server *httptest.Server, signer webhook.Signer, e webhook.Envelope, id, files string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ca := write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	options := map[string]any{"result_url": server.URL + "/v1/results/billing", "files_origin": files}
	results := "signature"
	if signer.Profile == "bearer" {
		results = "bearer"
		signer.Profile = webhook.Hybrid
	} else {
		options["signer"] = map[string]string{"profile": signer.Profile, "ed25519_key_id": signer.Ed25519KeyID, "ed25519_key_file": write("ed", signer.Ed25519Key), "ml_dsa_44_key_id": signer.MLDSAKeyID, "ml_dsa_44_key_file": write("ml", signer.MLDSAKey.Bytes())}
	}
	contract, err := os.ReadFile("../../examples/config/note.create.json")
	if err != nil {
		t.Fatal(err)
	}
	e.Type = "note.create"
	e.AuthMode = "signature"
	e.SignatureProfile = signer.Profile
	e.ContractSHA256 = fmt.Sprintf("%x", sha256.Sum256(contract))
	e.Destination = "https://executor.example/hooks"
	e.Payload = json.RawMessage(`{"title":"Test","content":"body"}`)
	e.Files = []webhook.File{{ID: id, Filename: "input.pdf", ContentType: "application/pdf", Size: 3, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte{0, 10, 255}))}}
	e.RequestedOutputs = []string{"/pdf"}
	trust := map[string]any{"target": e.Destination, "connection": e.ConnectionID, "profile": signer.Profile, "account": "", "results": results, "contract": contract, "files": true, "mldsa": map[string][]byte{signer.MLDSAKeyID: signer.MLDSAKey.PublicKey().Bytes()}, "ed25519": map[string][]byte{signer.Ed25519KeyID: signer.Ed25519Key[32:]}}
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	delivery := func(body []byte) []any {
		r, err := signer.NewDeliveryRequest(t.Context(), e.Destination, e.ActionID+".2", body, time.Now(), webhook.FileAccess{Token: "akd_" + strings.Repeat("a", 43), Expires: time.Now().Unix() + 300}, e.ExecutionID, e.ResultAccess)
		if err != nil {
			t.Fatal(err)
		}
		var headers [][2]string
		for k, v := range r.Header {
			headers = append(headers, [2]string{k, v[0]})
		}
		return []any{trust, "POST", e.Destination, headers, body}
	}
	invalid := [][]any{
		delivery(bytes.Replace(body, []byte(`"title":"Test"`), []byte(`"title":123`), 1)),
		delivery(bytes.Replace(body, []byte(`"title":"Test"`), []byte(`"title":"test","title":"Test"`), 1)),
	}
	raw, err := json.Marshal([]any{delivery(body), options, invalid})
	if err != nil {
		t.Fatal(err)
	}
	script := "scripts/tooling/check-executor.py"
	if lang == "node" {
		script = "scripts/tooling/check-executor.cjs"
	}
	cmd := exec.CommandContext(t.Context(), lang, script)
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "SSL_CERT_FILE="+ca, "NODE_EXTRA_CA_CERTS="+ca)
	cmd.Stdin = bytes.NewReader(raw)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", lang, err, output)
	}
}
