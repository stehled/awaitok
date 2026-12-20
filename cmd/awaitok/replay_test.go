package main_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const original = `{"connection":"local","request_id":"retry","payload":{"title":"Hi","content":"Hello"}}`

type proposalResult struct {
	IsError           bool
	Content           []struct{ Text string }
	StructuredContent struct {
		ID     string `json:"action_id"`
		Status any
		Code   string
	}
}

func (s *service) submit(t *testing.T, user, args string) proposalResult {
	t.Helper()
	call := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_note_create","arguments":%s}}`, args)
	body := request(t, s.mcp, "mcp.example.org", s.token(t, "agent", user, nil), call, 200)
	for line := range strings.SplitSeq(body, "\n") {
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			var reply struct{ Result proposalResult }
			check(t, json.Unmarshal([]byte(data), &reply))
			return reply.Result
		}
	}
	t.Fatalf("missing MCP result: %s", body)
	return proposalResult{}
}

func (s *service) pendingID(t *testing.T, user, args string) string {
	t.Helper()
	result := s.submit(t, user, args)
	if result.IsError || result.StructuredContent.Status != "pending" || result.StructuredContent.ID == "" {
		t.Fatalf("expected pending proposal: %+v", result)
	}
	return result.StructuredContent.ID
}

func TestProposalReplay(t *testing.T) {
	s := launch(t)
	var ids [6]string
	t.Run("concurrent", func(t *testing.T) {
		for i := range ids {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				ids[i] = s.pendingID(t, "demo", original)
			})
		}
	})
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("concurrent requests created different actions: %v", ids)
		}
	}
	check(t, s.cmd.Process.Signal(os.Interrupt))
	check(t, s.cmd.Wait())
	s = serveFixture(t, s.cmd.Dir, s.key)
	if got := s.pendingID(t, "demo", `{"connection":"local","request_id":"retry","payload":{ "content": "Hello", "title": "Hi" }}`); got != ids[0] {
		t.Fatalf("restart replay returned %s, want %s", got, ids[0])
	}
	if s.pendingID(t, "other", original) == ids[0] {
		t.Fatal("request ID crossed proposer scopes")
	}
	const independent = `{"connection":"local","payload":{"title":"Hi","content":"Hello"}}`
	first := s.pendingID(t, "demo", independent)
	if first == s.pendingID(t, "demo", independent) {
		t.Fatal("deduplicated proposals without request IDs")
	}
}

func TestProposalReplayConflict(t *testing.T) {
	s := launch(t, func(dir string, d obj) {
		path := filepath.Join(dir, "note.create.json")
		data, err := os.ReadFile(path)
		check(t, err)
		var contract obj
		check(t, json.Unmarshal(data, &contract))
		contract["inputSchema"].(obj)["properties"].(obj)["tags"] = obj{"type": "array", "items": obj{"type": "string"}}
		data, err = json.Marshal(contract)
		check(t, err)
		check(t, os.WriteFile(path, data, 0600))
		d["actions"].([]any)[0].(obj)["sha256"] = fmt.Sprintf("%x", sha256.Sum256(data))
	})
	const tagged = `{"connection":"local","request_id":"retry","payload":{"title":"Hi","content":"Hello","tags":["a","b"]}}`
	id := s.pendingID(t, "demo", tagged)
	for _, changed := range []string{
		strings.Replace(tagged, `"Hello"`, `"Hello "`, 1),
		strings.Replace(tagged, `"Hello"`, `123`, 1),
		strings.Replace(tagged, `["a","b"]`, `["b","a"]`, 1),
	} {
		result := s.submit(t, "demo", changed)
		if !result.IsError || result.StructuredContent.Status != float64(409) || result.StructuredContent.Code != "request_id_conflict" || len(result.Content) == 0 || result.Content[0].Text == "" {
			t.Errorf("expected request ID conflict for %s, got %+v", changed, result)
		}
	}
	if s.pendingID(t, "demo", tagged) != id {
		t.Fatal("conflict replaced the tagged proposal")
	}
}
