package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestConcurrencyLimits(t *testing.T) {
	raw, err := os.ReadFile("../../examples/config/files.json")
	if err != nil {
		t.Fatal(err)
	}
	contract, err := os.ReadFile("../../examples/config/note.files.json")
	if err != nil {
		t.Fatal(err)
	}
	type obj = map[string]any
	load := func(channel string, access, upload obj) (*Deployment, error) {
		t.Helper()
		var d obj
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		for k, v := range access {
			d["access"].(obj)[channel].(obj)[k] = v
		}
		for k, v := range upload {
			d["files"].(obj)["upload"].(obj)[k] = v
		}
		b, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		for name, data := range map[string][]byte{"deployment.json": b, "note.files.json": contract} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		return Load(filepath.Join(dir, "deployment.json"))
	}
	const requests, requestsPerUser = "max_concurrent_requests", "max_concurrent_requests_per_user"
	const uploads, uploadsPerUser = "max_concurrent_uploads", "max_concurrent_uploads_per_user"
	for _, tc := range []struct {
		access, upload obj
		want           [4]int
	}{
		{nil, nil, [4]int{64, 16, 8, 4}},
		{obj{requests: 200}, obj{uploads: 20}, [4]int{200, 50, 20, 10}},
		{obj{requests: 2}, obj{uploads: 1}, [4]int{2, 1, 1, 1}},
		{obj{requestsPerUser: 40}, obj{uploadsPerUser: 8}, [4]int{64, 40, 8, 8}},
	} {
		d, err := load("mcp", tc.access, tc.upload)
		if err != nil {
			t.Fatal(err)
		}
		if got := [4]int{d.Access.MCP.Requests, d.Access.MCP.RequestsPerUser, d.Files.Upload.Slots, d.Files.Upload.SlotsPerUser}; got != tc.want {
			t.Errorf("got %v, want %v", got, tc.want)
		}
	}
	for _, tc := range []struct {
		channel        string
		access, upload obj
	}{
		{"mcp", obj{requestsPerUser: 65}, nil},
		{"mcp", obj{requests: 0}, nil},
		{"mcp", nil, obj{uploads: 4, uploadsPerUser: 5}},
		{"ui", obj{requests: 10}, nil},
	} {
		if _, err := load(tc.channel, tc.access, tc.upload); err == nil {
			t.Errorf("accepted %v", tc)
		}
	}
}
