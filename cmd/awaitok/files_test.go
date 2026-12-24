package main_test

import (
	"awaitok/internal/proposal"
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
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
	"testing"
	"time"
)

func TestAttachmentDelivery(t *testing.T) {
	t.Run("bearer", func(t *testing.T) { attachmentDelivery(t, nil) })
	t.Run("signature", func(t *testing.T) {
		key, err := mldsa.GenerateKey(mldsa.MLDSA44())
		check(t, err)
		attachmentDelivery(t, &webhook.Signer{Profile: webhook.MLDSA44, MLDSAKeyID: "executor-1", MLDSAKey: key})
	})
}

func attachmentDelivery(t *testing.T, signer *webhook.Signer) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	addr := listener.Addr().String()
	check(t, listener.Close())
	base := "http://" + addr
	var verifier webhook.Verifier
	received := make(chan webhook.Envelope, 4)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		bad := r.Clone(r.Context())
		bad.Header.Set("AwaitOK-Files-Token", "akd_"+strings.Repeat("x", 43))
		bad.Body = io.NopCloser(bytes.NewReader(raw))
		if _, _, err := verifier.Verify(bad); err == nil {
			t.Error("accepted a modified access token")
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		e, _, err := verifier.Verify(r)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- e
		if len(received) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	s := launch(t, func(dir string, d obj) {
		pub, err := os.ReadFile(filepath.Join(dir, "ml.pub"))
		check(t, err)
		key, err := mldsa.NewPublicKey(mldsa.MLDSA44(), pub)
		check(t, err)
		verifier = webhook.Verifier{Profile: webhook.MLDSA44, Keys: map[string]*mldsa.PublicKey{"local": key}, TargetURI: "http://" + server.Listener.Addr().String() + "/notes"}
		server.Start()
		d["files"] = obj{"enabled": true, "listen": addr, "public_base_url": base, "allowed_content_types": []string{"text/plain"}, "max_storage_bytes": 10485760, "upload": obj{"max_file_bytes": 1048576, "max_user_bytes": 5242880}, "grants": obj{"upload": []string{"operator"}}}
		c := d["connections"].(obj)["local"].(obj)
		c["destination"] = verifier.TargetURI
		if signer != nil {
			check(t, os.WriteFile(filepath.Join(dir, "executor.pub"), signer.MLDSAKey.PublicKey().Bytes(), 0600))
			c["executor_auth"] = obj{"mode": "signature", "profile": "ml-dsa-44", "ml_dsa_44": obj{"key_id": signer.MLDSAKeyID, "public_key_file": "executor.pub"}}
		}
		c["files"] = obj{"enabled": true, "max_files": 3, "max_total_bytes": 3145728}
		a := d["actions"].([]any)[0].(obj)
		for _, x := range []obj{a, c} {
			x["grants"].(obj)["read_files"] = []string{"operator"}
		}
		a["rules"] = json.RawMessage(`[{"id":"automatic","decision":"approve","role":"operator","conditions":[{"path":"/title","op":"eq","value":"Hi"}]}]`)
		a["edit_paths"] = []string{"/title", "/content", "/attachments"}
		a["max_attempts"] = 2
		a["initial_backoff_seconds"] = 1
		data, err := os.ReadFile("../../examples/config/note.files.json")
		check(t, err)
		check(t, os.WriteFile(filepath.Join(dir, "note.create.json"), data, 0600))
		a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(data))
	})
	content := strings.Repeat("abc", 100000)
	call := func(name, args string) string {
		return request(t, s.mcp, "mcp.example.org", s.token(t, "agent", "demo", nil), fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args), http.StatusOK)
	}
	type reservation struct {
		ID     string `json:"file_id"`
		Upload struct{ URL, Token string }
	}
	reserve := func(key string) reservation {
		raw := call("create_upload", fmt.Sprintf(`{"filename":"<draft>.txt","content_type":"text/plain","size":%d,"request_id":%q}`, len(content), key))
		var reply struct {
			Result struct {
				StructuredContent reservation
			}
		}
		for line := range strings.SplitSeq(raw, "\n") {
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				check(t, json.Unmarshal([]byte(data), &reply))
			}
		}
		file := reply.Result.StructuredContent
		if file.ID == "" || !strings.HasPrefix(file.Upload.URL, base+"/v1/uploads/") {
			t.Fatal("missing reservation")
		}
		return file
	}
	file := reserve("one")
	put := func(file reservation, body string, want int) {
		req, err := http.NewRequest(http.MethodPut, file.Upload.URL, strings.NewReader(body))
		check(t, err)
		req.Header.Set("Authorization", "Bearer "+file.Upload.Token)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("If-None-Match", "*")
		resp, err := http.DefaultClient.Do(req)
		check(t, err)
		check(t, resp.Body.Close())
		if resp.StatusCode != want {
			t.Fatalf("upload: %d", resp.StatusCode)
		}
	}
	put(file, "short", http.StatusBadRequest)
	put(file, content, http.StatusCreated)
	put(file, content, http.StatusNotFound)
	removed := reserve("two")
	put(removed, content, http.StatusCreated)
	args := fmt.Sprintf(`{"connection":"local","request_id":"proposal","payload":{"title":"Hi","content":"Body","attachments":[%q,%q]}}`, file.ID, removed.ID)
	if !s.submit(t, "other", args).IsError {
		t.Fatal("cross-owner attachment")
	}
	id := s.pendingID(t, "demo", args)
	if s.pendingID(t, "demo", args) != id || !s.submit(t, "demo", strings.Replace(args, "proposal", "another", 1)).IsError {
		t.Fatal("reservation reuse")
	}
	path := "/actions/" + id
	human := s.token(t, "human", "demo", nil)
	page := s.page(t, human, path, nil, "", http.StatusOK)
	download := path + "/revisions/1/files/" + file.ID
	if !strings.Contains(page, "&lt;draft&gt;.txt") || !strings.Contains(page, download) || s.page(t, human, download, nil, "", http.StatusOK) != content {
		t.Fatal("review attachment")
	}
	s.page(t, s.token(t, "agent", "demo", nil), download, nil, "", http.StatusNotFound)
	preview := download + "?preview=1"
	if !strings.Contains(page, preview) {
		t.Fatal("missing preview link")
	}
	s.page(t, s.token(t, "agent", "demo", nil), preview, nil, "", http.StatusNotFound)
	for _, tc := range []struct{ path, kind, disposition string }{
		{download, "application/octet-stream", "attachment"},
		{preview, "text/plain; charset=utf-8", "inline"},
	} {
		req, err := http.NewRequest(http.MethodGet, "http://"+s.ui+tc.path, nil)
		check(t, err)
		req.Host = "ui.example.org"
		req.Header.Set("Cf-Access-Jwt-Assertion", human)
		resp, err := http.DefaultClient.Do(req)
		check(t, err)
		body, err := io.ReadAll(resp.Body)
		check(t, resp.Body.Close())
		check(t, err)
		if resp.StatusCode != 200 || string(body) != content || resp.Header.Get("Content-Type") != tc.kind || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), tc.disposition+";") || resp.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
			t.Fatal(tc.path, resp.StatusCode, resp.Header)
		}
	}
	stale := decisionForm(t, page, "approve")
	edit := decisionForm(t, page, "edit")
	edit.Set("remove", removed.ID)
	s.page(t, human, path+"/decision", edit, origin, http.StatusSeeOther)
	s.page(t, human, path+"/decision", stale, origin, http.StatusConflict)
	page = s.page(t, human, path, nil, "", http.StatusOK)
	s.page(t, human, path+"/decision", decisionForm(t, page, "approve"), origin, http.StatusSeeOther)
	if s.submit(t, "demo", args).StructuredContent.ID != id {
		t.Fatal("missing replay")
	}
	expectDelivery(t, s, id, "delivered")
	if len(received) != 2 {
		t.Fatal("missing retry")
	}
	first, second := <-received, <-received
	if first.Access.Token == second.Access.Token || first.ContentDigest != second.ContentDigest || first.ActionID != id || len(second.Files) != 1 {
		t.Fatal("retry changed approval or reused grant")
	}
	for _, e := range []webhook.Envelope{first, second} {
		var data bytes.Buffer
		if signer != nil {
			if err := e.Download(t.Context(), base, file.ID, io.Discard); err == nil {
				t.Fatal("accepted token alone")
			}
			check(t, e.DownloadSigned(t.Context(), base, file.ID, &data, *signer))
		} else {
			check(t, e.Download(t.Context(), base, file.ID, &data))
		}
		if data.String() != content {
			t.Fatal("invalid download")
		}
	}
	for _, endpoint := range []string{download, path + "/revisions/2/files/" + removed.ID} {
		req, err := http.NewRequest(http.MethodGet, base+"/v1"+endpoint, nil)
		check(t, err)
		req.Header.Set("Authorization", "Bearer "+second.Access.Token)
		if signer != nil {
			check(t, signer.SignDownload(req, time.Now()))
		}
		resp, err := http.DefaultClient.Do(req)
		check(t, err)
		check(t, resp.Body.Close())
		if resp.StatusCode != http.StatusNotFound {
			t.Fatal("access outside approved revision")
		}
	}
	download = path + "/revisions/2/files/" + file.ID
	req, err := http.NewRequest(http.MethodGet, base+"/v1"+download, nil)
	check(t, err)
	req.Header.Set("Authorization", "Bearer "+second.Access.Token)
	req.Header.Set("Range", "bytes=262140-262149")
	if signer != nil {
		check(t, signer.SignDownload(req, time.Now()))
	}
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	check(t, err)
	defer func() { check(t, resp.Body.Close()) }()
	part, err := io.ReadAll(resp.Body)
	check(t, err)
	if resp.StatusCode != http.StatusPartialContent || string(part) != content[262140:262150] {
		t.Fatal("incorrect byte range")
	}
	if signer == nil {
		checkAttachmentBackup(t, s, file.ID, content)
	}
	if signer != nil {
		replay, err := client.Do(req.Clone(t.Context()))
		check(t, err)
		check(t, replay.Body.Close())
		if replay.StatusCode != http.StatusNotFound {
			t.Fatal("accepted replayed executor signature")
		}
	}
}

func checkAttachmentBackup(t *testing.T, s *service, id, content string) {
	t.Helper()
	dir := t.TempDir()
	dest := filepath.Join(dir, "awaitok.db")
	backup := func(name string) error {
		cmd := exec.Command(s.cmd.Path, "backup", "--output", name)
		cmd.Dir = s.cmd.Dir
		return cmd.Run()
	}
	check(t, backup(dest))
	raw, err := os.ReadFile(dest)
	check(t, err)
	if bytes.Contains(raw, []byte(content[:2048])) || bytes.Contains(raw, []byte("file_blocks")) {
		t.Fatal("content stored in metadata snapshot")
	}
	rel := filepath.Join(id[:2], id+".blob")
	copied, err := os.ReadFile(filepath.Join(dest+".files", rel))
	check(t, err)
	if string(copied) != content {
		t.Fatal("backup differs from approved content")
	}
	if store, err := proposal.Open(dest); err == nil {
		check(t, store.Close())
		t.Fatal("restored database without files")
	}
	check(t, os.Remove(filepath.Join(dir, "files")))
	check(t, os.Rename(dest+".files", filepath.Join(dir, "files")))
	restored, err := proposal.Open(dest)
	check(t, err)
	check(t, restored.Close())
	// Damage only the isolated test instance after the last delivery.
	source := filepath.Join(s.cmd.Dir, "files", rel)
	check(t, os.WriteFile(source, []byte(strings.Repeat("x", len(content))), 0600))
	broken := filepath.Join(dir, "broken.db")
	if backup(broken) == nil {
		t.Fatal("published corrupt snapshot")
	}
	for _, path := range []string{broken, broken + ".files"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("incomplete backup left behind", path)
		}
	}
}
