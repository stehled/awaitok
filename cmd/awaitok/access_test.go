package main_test

import (
	"bufio"
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const issuer = "https://example.cloudflareaccess.com"

type obj = map[string]any

type service struct {
	key            *rsa.PrivateKey
	mcp, ui        string
	target         string
	cmd            *exec.Cmd
	stdout, stderr bytes.Buffer
	drained        chan struct{}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func launch(t *testing.T, customize ...func(string, obj)) *service {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "awaitok")
	out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput()
	if err != nil {
		t.Fatal(string(out), err)
	}
	check(t, exec.Command(exe, "init", dir).Run())
	file := filepath.Join(dir, "deployment.json")
	data, err := os.ReadFile(file)
	check(t, err)
	var d obj
	check(t, json.Unmarshal(data, &d))
	private := filepath.Join(dir, "ml")
	check(t, exec.Command(exe, "keygen", private, private+".pub").Run())
	d["signing_key_file"] = private
	d["management"] = obj{"listen": "127.0.0.1:0"}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	check(t, err)
	d["access"] = obj{
		"issuer": issuer,
		"keys":   obj{"one": base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PublicKey(&key.PublicKey))},
		"mcp":    obj{"host": "mcp.example.org", "audience": "agent", "listen": "127.0.0.1:0"},
		"ui":     obj{"host": "ui.example.org", "audience": "human", "listen": "127.0.0.1:0"},
	}
	d["roles"] = obj{"viewer": []obj{{"issuer": issuer, "subject": "viewer"}}, "operator": []obj{{"issuer": issuer, "subject": "demo"}, {"issuer": issuer, "subject": "other"}}}
	// Even tests focused on review can approve work. Never send test
	// deliveries to an existing listener on the example port.
	receiver := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(receiver.Close)
	d["connections"].(obj)["local"].(obj)["destination"] = receiver.URL + "/notes"
	for _, configure := range customize {
		configure(dir, d)
	}
	data, err = json.Marshal(d)
	check(t, err)
	check(t, os.WriteFile(file, data, 0600))
	s := serveFixture(t, dir, key)
	s.target = d["connections"].(obj)["local"].(obj)["destination"].(string)
	return s
}

func serveFixture(t *testing.T, dir string, key *rsa.PrivateKey) *service {
	t.Helper()
	cmd := exec.Command(filepath.Join(dir, "awaitok"), "serve")
	cmd.Dir = dir
	s := &service{key: key, cmd: cmd, drained: make(chan struct{})}
	cmd.Stderr = &s.stderr
	stdout, writer, err := os.Pipe()
	check(t, err)
	cmd.Stdout = writer
	err = cmd.Start()
	writer.Close()
	check(t, err)
	defer func() {
		if s.mcp == "" {
			stdout.Close()
		}
	}()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	reader := bufio.NewReader(io.TeeReader(stdout, &s.stdout))
	line, err := reader.ReadBytes('\n')
	check(t, err)
	var ready struct{ MCP, UI string }
	check(t, json.Unmarshal(line, &ready))
	s.mcp, s.ui = ready.MCP, ready.UI
	if s.mcp == "" || s.ui == "" {
		t.Fatal("missing startup listeners")
	}
	go func() { defer close(s.drained); defer stdout.Close(); io.Copy(io.Discard, reader) }()
	return s
}

func (s *service) token(t *testing.T, audience, subject string, changes obj) string {
	now := time.Now().Unix()
	claims := obj{"iss": issuer, "aud": []string{audience}, "sub": subject, "type": "app", "email": "demo@example.org", "iat": now, "nbf": now, "exp": now + 300}
	for k, v := range changes {
		claims[k] = v
	}
	encode := base64.RawURLEncoding.EncodeToString
	data, err := json.Marshal(claims)
	check(t, err)
	input := encode([]byte(`{"alg":"RS256","kid":"one"}`)) + "." + encode(data)
	hash := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, hash[:])
	check(t, err)
	return input + "." + encode(sig)
}

const listTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`

func request(t *testing.T, addr, host, token, body string, want int) string {
	t.Helper()
	return assertionRequest(t, addr, host, "Cf-Access-Jwt-Assertion", token, body, want)
}

func assertionRequest(t *testing.T, addr, host, header, token, body string, want int) string {
	t.Helper()
	method, path := "POST", "/mcp"
	if body == "" {
		method, path = "GET", "/"
	}
	req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
	check(t, err)
	req.Host = host
	req.Header.Set(header, token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	check(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	check(t, err)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: got %d %q, want %d", method, host, resp.StatusCode, data, want)
	}
	return string(data)
}

func TestSeparateApplications(t *testing.T) {
	s := launch(t)
	agent, human := s.token(t, "agent", "demo", nil), s.token(t, "human", "demo", nil)
	if !strings.Contains(request(t, s.mcp, "mcp.example.org", agent, listTools, 200), "propose_note_create") {
		t.Fatal("missing tool")
	}
	request(t, s.ui, "ui.example.org", human, "", 200)
	request(t, s.ui, "ui.example.org", agent, "", 401)
	request(t, s.mcp, "mcp.example.org", human, listTools, 401)
	request(t, s.mcp, "ui.example.org", agent, listTools, 403)
	request(t, s.ui, "mcp.example.org", human, "", 403)
}

func TestAccessAssertions(t *testing.T) {
	s := launch(t)
	now := time.Now().Unix()
	for _, change := range []obj{
		{"iss": "https://other.cloudflareaccess.com"}, {"exp": now - 1}, {"exp": nil}, {"iat": nil}, {"iat": now + 120}, {"nbf": now + 120}, {"sub": ""}, {"email": nil}, {"type": "service_token"}, {"aud": []string{"agent", "human"}},
	} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			request(t, s.mcp, "mcp.example.org", s.token(t, "agent", "demo", change), listTools, 401)
		})
	}
	request(t, s.ui, "ui.example.org", "", "", 401)
	request(t, s.ui, "ui.example.org", s.token(t, "human", "unknown", nil), "", 403)
	wrongKey, err := rsa.GenerateKey(rand.Reader, 2048)
	check(t, err)
	s.key = wrongKey
	request(t, s.ui, "ui.example.org", s.token(t, "human", "demo", nil), "", 401)
}

func TestMCPStreamPermissions(t *testing.T) {
	s := launch(t)
	rpc := func(user, body string) string {
		return request(t, s.mcp, "mcp.example.org", s.token(t, "agent", user, nil), body, 200)
	}
	if body := rpc("viewer", listTools); !strings.Contains(body, "data:") || strings.Contains(body, "propose_note_create") {
		t.Fatalf("expected filtered SSE response, got %s", body)
	}
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_note_create","arguments":{"connection":"local","payload":{"title":"Hi","content":"Hello"}}}}`
	if !strings.Contains(rpc("viewer", call), `"isError":true`) {
		t.Fatal("unauthorized proposal succeeded")
	}
	result := rpc("demo", call)
	_, tail, ok := strings.Cut(result, `"action_id":"`)
	if !ok {
		t.Fatal(result)
	}
	id, _, _ := strings.Cut(tail, `"`)
	get := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_action","arguments":{"action_id":%q}}}`, id)
	if !strings.Contains(rpc("demo", get), "pending") || !strings.Contains(rpc("other", get), "action unavailable") {
		t.Fatal("status ownership check failed")
	}
}

func TestServerBoundsAndShutdown(t *testing.T) {
	s := launch(t)
	tok := s.token(t, "agent", "demo", nil)
	request(t, s.mcp, "mcp.example.org", tok, strings.Repeat("x", 1<<20+1), 413)
	t.Run("header limit", func(t *testing.T) {
		request(t, s.ui, "ui.example.org", strings.Repeat("x", 24<<10), "", 431)
	})
	t.Run("slow streamed request", func(t *testing.T) {
		conn, err := net.Dial("tcp", s.mcp)
		check(t, err)
		defer conn.Close()
		check(t, conn.SetDeadline(time.Now().Add(6*time.Second)))
		_, err = fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: mcp.example.org\r\nCf-Access-Jwt-Assertion: %s\r\nAccept: text/event-stream, application/json\r\nContent-Length: 500\r\nConnection: close\r\n\r\n{", tok)
		check(t, err)
		data, err := io.ReadAll(conn)
		check(t, err)
		if strings.Contains(string(data), "200 OK") {
			t.Fatal("accepted stalled request")
		}
	})
	check(t, s.cmd.Process.Signal(syscall.SIGTERM))
	check(t, s.cmd.Wait())
}

func TestJWTGateway(t *testing.T) {
	const authority = "https://id.example.org/realms/awaitok"
	const header = "X-AwaitOK-Assertion"
	s := launch(t, func(_ string, d obj) {
		a := d["access"].(obj)
		a["provider"], a["issuer"] = "jwt", authority
		d["roles"] = obj{"operator": []obj{{"issuer": authority, "subject": "demo"}}, "viewer": []obj{{"issuer": authority, "subject": "viewer"}}}
	})
	token := func(audience string) string {
		return s.token(t, audience, "demo", obj{"iss": authority, "type": nil, "email": nil})
	}
	agent, human := token("agent"), token("human")
	assertionRequest(t, s.mcp, "mcp.example.org", header, agent, listTools, 200)
	assertionRequest(t, s.ui, "ui.example.org", header, human, "", 200)
	assertionRequest(t, s.ui, "ui.example.org", header, agent, "", 401)
	assertionRequest(t, s.mcp, "mcp.example.org", header, human, listTools, 401)
	assertionRequest(t, s.ui, "ui.example.org", header, s.token(t, "human", "demo", nil), "", 401)
	request(t, s.ui, "ui.example.org", human, "", 401)
}
