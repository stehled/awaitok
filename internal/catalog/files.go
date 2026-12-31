package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type FileSettings struct {
	Enabled       bool
	Listen        string
	PublicBaseURL string   `json:"public_base_url"`
	Types         []string `json:"allowed_content_types"`
	MinFree       int64    `json:"min_free_bytes"`
	Storage       int64    `json:"max_storage_bytes"`
	Grants        map[string][]string
	Upload        struct {
		TTL        int64 `json:"token_ttl_seconds"`
		Unattached int64 `json:"unattached_ttl_seconds"`
		Max        int64 `json:"max_file_bytes"`
		User       int64 `json:"max_user_bytes"`
		Slots      int   `json:"max_concurrent_uploads"`
		// An executor's output files count against its Connection.
		SlotsPerUser int `json:"max_concurrent_uploads_per_user"`
	}
	Retention struct {
		Delivered  int64 `json:"delivered_seconds"`
		Unresolved int64 `json:"unresolved_seconds"`
	}
	Download struct {
		TTL   int64 `json:"token_ttl_seconds"`
		Slots int   `json:"max_concurrent_downloads"`
	}
}
type FileLimits struct {
	Enabled bool
	Count   int      `json:"max_files"`
	Total   int64    `json:"max_total_bytes"`
	TTL     int64    `json:"download_token_ttl_seconds"`
	Types   []string `json:"-"`
	Max     int64    `json:"-"`
	Origin  string   `json:"-"`
}

func defaultFiles() (f FileSettings) {
	f.Listen = "127.0.0.1:8083"
	f.MinFree = 256 << 20
	f.Upload.TTL = 900
	f.Upload.Unattached = 3600
	f.Upload.Slots = 8
	f.Retention.Delivered = 86400
	f.Retention.Unresolved = 7 * 86400
	f.Download.TTL = 3600
	f.Download.Slots = 8
	return
}

func (d *Deployment) validateFiles() error {
	f := d.Files
	if f.Enabled {
		u, err := url.Parse(f.PublicBaseURL)
		addr, e := netip.ParseAddrPort(f.Listen)
		if err != nil || e != nil || addr.Port() == 0 || u.Hostname() == "" || u.User != nil || f.PublicBaseURL != u.Scheme+"://"+u.Host || strings.EqualFold(u.Host, d.Access.MCP.Host) || strings.EqualFold(u.Host, d.Access.UI.Host) ||
			u.Scheme != "https" && (u.Scheme != "http" || !addr.Addr().IsLoopback() || u.Host != f.Listen) || f.Upload.Max > f.Upload.User || f.Upload.User > f.Storage {
			return errors.New("invalid files origin, listener or quotas")
		}
		if d.Files.Upload.SlotsPerUser, err = perUserLimit(f.Upload.SlotsPerUser, f.Upload.Slots, 2); err != nil {
			return fmt.Errorf("files.upload.max_concurrent_uploads_per_user: %w", err)
		}
		for _, r := range f.Grants["upload"] {
			if _, ok := d.Roles[r]; !ok {
				return errors.New("unknown upload role")
			}
		}
	}
	for id, c := range d.Connections {
		if !c.Files.Enabled {
			continue
		}
		if !f.Enabled || c.Files.TTL > f.Download.TTL {
			return errors.New("invalid connection files settings")
		}
		if c.Files.TTL == 0 {
			c.Files.TTL = f.Download.TTL
		}
		c.Files.Origin = f.PublicBaseURL
		c.Files.Types = f.Types
		c.Files.Max = f.Upload.Max
		d.Connections[id] = c
	}
	return nil
}

type fileNode struct {
	Ref        string               `json:"$ref"`
	Defs       map[string]*fileNode `json:"$defs"`
	Properties map[string]*fileNode
	Items      *fileNode
	File       *FilePolicy `json:"x-awaitok-file"`
	MediaType  string      `json:"x-awaitok-media-type"`
}
type FilePolicy struct {
	ContentTypes []string
	MaxBytes     int64
}
type FileRef struct {
	ID, Path string
	Policy   *FilePolicy
}

func (a *Action) loadFiles(d *Deployment) error {
	var root fileNode
	if err := json.Unmarshal(a.Definition.InputSchema, &root); err != nil {
		return err
	}
	var check func(*fileNode) error
	check = func(n *fileNode) error {
		if n == nil {
			return nil
		}
		if n.File != nil {
			if !slices.ContainsFunc(n.File.ContentTypes, func(t string) bool { return slices.Contains(d.Files.Types, t) }) {
				return errors.New("no permitted content type for file field")
			}
			a.FileSchema = &root
		}
		for _, set := range []map[string]*fileNode{n.Defs, n.Properties} {
			for _, child := range set {
				if err := check(child); err != nil {
					return err
				}
			}
		}
		return check(n.Items)
	}
	if err := check(&root); err != nil {
		return err
	}
	if a.FileSchema != nil && !slices.ContainsFunc(a.Connections, func(id string) bool { return d.Connections[id].Files.Enabled }) {
		return errors.New("file contract needs a file-enabled connection")
	}
	if a.FileSchema != nil && !d.Files.Enabled {
		return errors.New("file contract requires files.enabled")
	}
	return nil
}

// FileRefs follows local references against the already validated payload.
func (a Action) FileRefs(payload any) ([]FileRef, error) {
	var refs []FileRef
	var walk func(*fileNode, any, string) error
	walk = func(n *fileNode, v any, path string) error {
		for i := 0; n != nil && n.Ref != ""; i++ {
			if i >= len(a.FileSchema.Defs) {
				return errors.New("unresolved file schema")
			}
			name, err := url.PathUnescape(strings.TrimPrefix(n.Ref, "#/$defs/"))
			if err != nil {
				return err
			}
			n = a.FileSchema.Defs[strings.NewReplacer("~1", "/", "~0", "~").Replace(name)]
		}
		if n == nil {
			return errors.New("missing file schema")
		}
		if n.File != nil {
			id, _ := v.(string)
			refs = append(refs, FileRef{id, path, n.File})
		}
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if err := walk(n.Properties[k], x[k], path+"/"+strings.NewReplacer("~", "~0", "/", "~1").Replace(k)); err != nil {
					return err
				}
			}
		case []any:
			for i, item := range x {
				if err := walk(n.Items, item, path+"/"+strconv.Itoa(i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if a.FileSchema == nil {
		return nil, nil
	}
	err := walk(a.FileSchema, payload, "")
	return refs, err
}

func (d *Deployment) CanUpload(p Principal) bool {
	for _, r := range d.Files.Grants["upload"] {
		if slices.Contains(d.Roles[r], p) {
			return d.Files.Enabled
		}
	}
	return false
}
