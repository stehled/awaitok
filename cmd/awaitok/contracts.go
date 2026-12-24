package main

import (
	"awaitok/internal/catalog"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"time"
)

const manifestPath = "/.well-known/awaitok.json"

type entry struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	Href      string `json:"href"`
	Signature string `json:"signature,omitempty"`
}
type manifest struct {
	Version   int     `json:"manifest_version"`
	Contracts []entry `json:"contracts"`
}
type contractLock struct {
	Origin string `json:"origin"`
	Entry  entry  `json:"entry"`
	SHA    string `json:"sha256"`
}

var errImport = errors.New("invalid contract import")
var hrefPath = regexp.MustCompile(`^/\.well-known/awaitok/[a-zA-Z0-9._/-]+\.json$`)

func contractClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableCompression: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func strict(raw []byte, v any) error {
	if err := catalog.CheckJSON(raw); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}
func fetchContract(client *http.Client, origin, href string) ([]byte, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host || href != manifestPath && (!hrefPath.MatchString(href) || path.Clean(href) != href) {
		return nil, errImport
	}
	req, err := http.NewRequest(http.MethodGet, origin+href, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return nil, errImport
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, errImport
	}
	return raw, nil
}
func discover(client *http.Client, origin string) (manifest, error) {
	var m manifest
	raw, err := fetchContract(client, origin, manifestPath)
	if err != nil {
		return m, err
	}
	if catalog.DecodeFixture("manifest", raw, &m) != nil {
		return m, errImport
	}
	seen := map[string]bool{}
	for _, e := range m.Contracts {
		k := fmt.Sprintf("%s@%d", e.Type, e.Version)
		if seen[k] || path.Clean(e.Href) != e.Href {
			return m, errImport
		}
		seen[k] = true
	}
	return m, nil
}
func (l contractLock) verify(raw []byte, key string) error {
	c, err := catalog.InspectContract(raw)
	if err != nil || c.Type != l.Entry.Type || c.Version != l.Entry.Version || fmt.Sprintf("%x", sha256.Sum256(raw)) != l.SHA {
		return errImport
	}
	if key != "" {
		pub, err := os.ReadFile(key)
		sig, e := base64.StdEncoding.DecodeString(l.Entry.Signature)
		if err != nil || e != nil || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, append([]byte("awaitok-contract-v1\n"), raw...), sig) {
			return errImport
		}
	}
	return nil
}
func signContract(file, key string, out io.Writer) error {
	raw, err := os.ReadFile(file)
	if err != nil || len(raw) > 1<<20 {
		return errImport
	}
	if _, err = catalog.InspectContract(raw); err != nil {
		return errImport
	}
	sk, err := os.ReadFile(key)
	if err != nil || len(sk) != ed25519.PrivateKeySize || !bytes.Equal(sk, ed25519.NewKeyFromSeed(sk[:32])) {
		return errImport
	}
	sig := ed25519.Sign(sk, append([]byte("awaitok-contract-v1\n"), raw...))
	_, err = fmt.Fprintln(out, base64.StdEncoding.EncodeToString(sig))
	return err
}
func contracts(args []string, out io.Writer, client *http.Client) error {
	if len(args) == 4 && args[0] == "sign" && args[1] == "--key" {
		return signContract(args[3], args[2], out)
	}
	if len(args) < 2 {
		return errUsage
	}
	f := flag.NewFlagSet("contracts", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	pin := f.String("sha256", "", "approved digest")
	pub := f.String("public-key", "", "trusted Ed25519 public key")
	typ := f.String("type", "", "action type")
	version := f.Int("version", 0, "contract version")
	dir := f.String("dir", "", "new staging directory")
	if f.Parse(args[1:]) != nil || f.NArg() != 1 {
		return errUsage
	}
	arg := f.Arg(0)
	enc := json.NewEncoder(out)
	switch args[0] {
	case "discover":
		if f.NFlag() != 0 {
			return errUsage
		}
		m, err := discover(client, arg)
		if err != nil {
			return err
		}
		return enc.Encode(m)
	case "install":
		if *dir == "" || *version < 1 || *typ == "" || (*pub == "" && *pin == "") {
			return errUsage
		}
		m, err := discover(client, arg)
		if err != nil {
			return err
		}
		for _, e := range m.Contracts {
			if e.Type != *typ || e.Version != *version {
				continue
			}
			raw, err := fetchContract(client, arg, e.Href)
			if err != nil {
				return err
			}
			l := contractLock{arg, e, fmt.Sprintf("%x", sha256.Sum256(raw))}
			if *pin != "" && l.SHA != *pin {
				return errImport
			}
			if err = l.verify(raw, *pub); err != nil {
				return err
			}
			lock, err := json.MarshalIndent(l, "", "  ")
			if err != nil {
				return err
			}
			if err = os.Mkdir(*dir, 0700); err != nil {
				return err
			}
			if err = os.WriteFile(filepath.Join(*dir, "contract.json"), raw, 0600); err == nil {
				err = os.WriteFile(filepath.Join(*dir, "awaitok.lock.json"), append(lock, '\n'), 0600)
			}
			if err != nil {
				_ = os.RemoveAll(*dir)
				return err
			}
			return enc.Encode(l)
		}
		return errImport
	case "verify", "outdated":
		if *dir != "" || *typ != "" || *version != 0 {
			return errUsage
		}
		var l contractLock
		lock, err := os.ReadFile(filepath.Join(arg, "awaitok.lock.json"))
		if err != nil || strict(lock, &l) != nil || (*pin != "" && l.SHA != *pin) {
			return errImport
		}
		raw, err := os.ReadFile(filepath.Join(arg, "contract.json"))
		if err != nil || l.verify(raw, *pub) != nil {
			return errImport
		}
		if args[0] == "verify" {
			return enc.Encode(l)
		}
		m, err := discover(client, l.Origin)
		if err != nil {
			return err
		}
		latest := 0
		for _, e := range m.Contracts {
			if e.Type == l.Entry.Type {
				latest = max(latest, e.Version)
			}
		}
		if latest == 0 {
			return errImport
		}
		return enc.Encode(map[string]any{"installed": l.Entry.Version, "latest": latest, "outdated": latest > l.Entry.Version})
	}
	return errUsage
}
