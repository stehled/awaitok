package webhook_test

import (
	"awaitok/pkg/webhook"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeCredentialHeaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	write := func(data string) {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("fixture\r\n")
	auth := webhook.Credential{Mode: "bearer", SecretFile: path}
	h := make(http.Header)
	if err := auth.Apply(h); err != nil || h.Get("Authorization") != "Bearer fixture" {
		t.Fatal("missing bearer token")
	}
	api := webhook.Credential{Mode: "api_key", SecretFile: path, Header: "X-Notes-Api-Key"}
	if err := api.Apply(h); err == nil {
		t.Error("allowed conflicting credentials")
	}
	h = make(http.Header)
	if err := api.Apply(h); err != nil || h.Get(api.Header) != "fixture" {
		t.Fatal("missing API key")
	}
	for _, name := range []string{"Signature", "Content-Digest", "Host", "Authorization", "Idempotency-Key", "X-Forwarded-Api-Key", "X-a\r\nb-Api-Key"} {
		api.Header = name
		if err := api.Apply(make(http.Header)); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for _, value := range []string{"fixture\r", "fixture\r\nX-Test: hi", "fixture\n\n", "", "fixture\x00"} {
		write(value)
		if err := auth.Apply(make(http.Header)); err == nil || strings.Contains(err.Error(), "fixture") {
			t.Error("accepted or disclosed malformed token")
		}
	}
}
