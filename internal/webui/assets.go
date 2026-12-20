package webui

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
)

// Only exact, content-addressed public resources are routable. The
// embedded template tree and filesystem directories have no handlers.
type assets struct {
	urls map[string]string
	mux  *http.ServeMux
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
		a.urls[name] = path
		a.mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFileFS(w, r, root, name)
		})
		return nil
	})
	return a, err
}

func (a *assets) url(name string) (string, error) {
	path, ok := a.urls[name]
	if !ok {
		return "", fmt.Errorf("unknown UI asset %q", name)
	}
	return path, nil
}

func (r *Renderer) Assets() http.Handler { return r.assets.mux }
