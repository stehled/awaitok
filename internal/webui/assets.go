package webui

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
)

// Only exact, content-addressed public resources are routable. The
// embedded template tree and filesystem directories have no handlers.
type assets struct {
	integrity string
	urls      map[string]string
	mux       *http.ServeMux
}

func loadAssets() (*assets, error) {
	root, err := fs.Sub(resources, "assets")
	if err != nil {
		return nil, err
	}
	a := &assets{urls: make(map[string]string), mux: http.NewServeMux()}
	err = fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		path := fmt.Sprintf("/assets/%x/%s", sha256.Sum256(data), name)
		if name == "js/ui.js" {
			sum := sha256.Sum256(data)
			a.integrity = "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
		}
		a.urls[name] = path
		a.mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFileFS(w, r, root, name)
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	icons := []map[string]string{
		{"src": "favicon.svg", "type": "image/svg+xml", "sizes": "any", "purpose": "any"},
		{"src": "icon-192.png", "type": "image/png", "sizes": "192x192", "purpose": "any"},
		{"src": "icon-512.png", "type": "image/png", "sizes": "512x512", "purpose": "any"},
		{"src": "icon-maskable-512.png", "type": "image/png", "sizes": "512x512", "purpose": "maskable"},
	}
	for _, icon := range icons {
		if icon["src"], err = a.url(icon["src"]); err != nil {
			return nil, err
		}
	}
	a.mux.HandleFunc("GET /assets/app.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		json.NewEncoder(w).Encode(map[string]any{
			"name": "AwaitOK", "short_name": "AwaitOK", "start_url": "/", "scope": "/", "display": "standalone",
			"background_color": "#f6f8f7", "icons": icons,
		})
	})
	return a, nil
}

func (a *assets) url(name string) (string, error) {
	path, ok := a.urls[name]
	if !ok {
		return "", fmt.Errorf("unknown UI asset %q", name)
	}
	return path, nil
}

func (r *Renderer) Assets() http.Handler { return r.assets.mux }
