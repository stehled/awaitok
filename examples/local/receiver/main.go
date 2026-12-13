// Run from the repository root. This disposable receiver trusts a public
// fixture key. Never expose it outside loopback or connect it to real data.
package main

import (
	"crypto/mldsa"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"awaitok/examples/local/executor"
	"awaitok/pkg/webhook"
)

const addr = "127.0.0.1:9000"

func main() {
	raw, err := os.ReadFile("testdata/signatures/ml-dsa-44/vectors.json")
	if err != nil {
		log.Fatal(err)
	}
	var fixture struct{ Keys map[string][]byte }
	if err := json.Unmarshal(raw, &fixture); err != nil {
		log.Fatal(err)
	}
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), fixture.Keys["test-ml"])
	if err != nil {
		log.Fatal(err)
	}
	notes, err := executor.Open(":memory:", webhook.Verifier{
		TargetURI: "http://" + addr + "/webhook", Profile: webhook.MLDSA44,
		Keys: map[string]*mldsa.PublicKey{"test-ml": pk},
	}, executor.Binding{ConnectionID: "local", AccountID: "test", Operations: []string{"note.create"}, Auth: webhook.Credential{Mode: "signature"}})
	if err != nil {
		log.Fatal(err)
	}
	defer notes.Close()
	mux := http.NewServeMux()
	mux.Handle("POST /webhook", notes)
	mux.HandleFunc("GET /count", func(w http.ResponseWriter, r *http.Request) {
		rows, err := notes.Notes()
		if err != nil {
			http.Error(w, "count unavailable", 500)
			return
		}
		fmt.Fprintln(w, len(rows))
	})
	server := http.Server{Addr: addr, Handler: mux, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second}
	log.Print("Disposable receiver: http://" + addr + "/webhook")
	if err := server.ListenAndServe(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
