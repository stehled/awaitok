package main

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

// These publicly reproducible test identities have no deployment authority.
func conformanceSigner(profile string) (webhook.Signer, error) {
	ml := sha256.Sum256([]byte("AwaitOK public test key ml-dsa-44"))
	ed := sha256.Sum256([]byte("AwaitOK public test key ed25519"))
	sk, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), ml[:])
	if err != nil {
		return webhook.Signer{}, err
	}
	s := webhook.Signer{
		Profile: profile, MLDSAKeyID: "test-ml", MLDSAKey: sk,
		Ed25519KeyID: "test-ed", Ed25519Key: ed25519.NewKeyFromSeed(ed[:]),
	}
	return s, s.Validate()
}

func testExecutor(args []string) error {
	f := flag.NewFlagSet("test-executor", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	target := f.String("url", "", "disposable loopback HTTP endpoint")
	contract := f.String("contract", "", "local contract file")
	payload := f.String("payload", "", "synthetic payload file")
	profile := f.String("profile", webhook.MLDSA44, "test signing profile")
	connection := f.String("connection", "local", "test Connection ID")
	account := f.String("external-account-id", "", "optional test account ID")
	if err := f.Parse(args); err != nil {
		return errors.New("usage: test-executor --url URL --contract FILE --payload FILE [--profile PROFILE] [--connection ID] [--external-account-id ID]")
	}
	u, err := url.Parse(*target)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Fragment != "" || u.String() != *target {
		return errors.New("expected a loopback HTTP URL")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return errors.New("expected a numeric loopback address")
	}
	if f.NArg() != 0 || *connection == "" || *contract == "" || *payload == "" {
		return errors.New("provide a contract, payload and Connection")
	}
	signer, err := conformanceSigner(*profile)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*contract)
	if err != nil {
		return errors.New("cannot read contract")
	}
	data, err := os.ReadFile(*payload)
	if err != nil {
		return errors.New("cannot read payload")
	}
	kind, err := catalog.ValidateExample(raw, data)
	if err != nil {
		return errors.New("invalid contract or sample payload")
	}
	e := webhook.Envelope{
		ActionID: uuid.NewString(), Revision: 1, Type: kind,
		SignatureProfile: *profile, AuthMode: "signature",
		ConnectionID: *connection, ConnectionLabel: "Test", ExternalAccountID: *account,
		Destination: *target, Payload: data,
		ContractSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)),
		ConfigSHA256:   fmt.Sprintf("%x", sha256.Sum256([]byte("test configuration"))),
	}
	client := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true}, // No environment proxy.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	failed := false
	probes := []string{"valid", "duplicate", "altered", "expired", "invalid signature"}
	if *profile == webhook.Hybrid {
		probes = append(probes, "invalid ed25519")
	}
	for _, name := range probes {
		accept := name == "valid" || name == "duplicate"
		// Give each rejection probe a fresh identity so deduplication can't mask it.
		if !accept {
			e.ActionID = uuid.NewString()
		}
		body, err := json.Marshal(e)
		if err != nil || len(body) >= 1<<20 {
			return errors.New("invalid or oversized sample")
		}
		now := time.Now()
		if name == "expired" {
			now = now.Add(-2 * time.Minute)
		}
		req, err := signer.NewRequest(context.Background(), *target, e.ActionID+".1", body, now)
		if err != nil {
			return errors.New("cannot sign sample")
		}
		switch name {
		case "altered":
			req.Body = io.NopCloser(bytes.NewReader(append(body, ' ')))
			req.ContentLength++
		case "invalid signature", "invalid ed25519":
			sig := req.Header.Get("Signature")
			i := strings.IndexByte(sig, ':') + 1
			if name == "invalid ed25519" {
				i = strings.Index(sig, "sig2=:") + len("sig2=:")
			}
			replacement := "A"
			if sig[i] == 'A' {
				replacement = "B"
			}
			req.Header.Set("Signature", sig[:i]+replacement+sig[i+1:])
		}
		res, err := client.Do(req)
		if err != nil {
			fmt.Println("FAIL", name, "transport error")
			failed = true
			continue
		}
		res.Body.Close()
		code := res.StatusCode
		result := "PASS"
		if (accept && code != 200 && code != 201) || (!accept && code != 400 && code != 401 && code != 403) {
			result = "FAIL"
			failed = true
		}
		fmt.Println(result, name, code)
	}
	fmt.Println("single effect: unverified")
	if failed {
		return errors.New("executor conformance failed")
	}
	return nil
}
