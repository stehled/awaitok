package webui

import (
	"bytes"
	"html/template"
	"net/http"
)

const (
	InboxPage          = "page.inbox"
	ActionPage         = "page.action"
	HistoryPage        = "page.history"
	HistoryDetailPage  = "page.history-detail"
	DeliveriesPage     = "page.deliveries"
	DeliveryDetailPage = "page.delivery-detail"
)

type Renderer struct {
	templates *template.Template
	assets    *assets
}

func New() (*Renderer, error) {
	a, err := loadAssets()
	if err != nil {
		return nil, err
	}
	t, err := template.New("ui").Option("missingkey=error").Funcs(template.FuncMap{"asset": a.url}).ParseFS(resources,
		"templates/layouts/*.html", "templates/components/*.html", "templates/pages/*.html")
	if err != nil {
		return nil, err
	}
	return &Renderer{templates: t, assets: a}, nil
}

// Buffer the full page so a template error cannot expose a partial form.
func (r *Renderer) Render(w http.ResponseWriter, page string, model any) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; script-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	h.Set("X-Content-Type-Options", "nosniff")
	var buf bytes.Buffer
	if err := r.templates.ExecuteTemplate(&buf, page, model); err != nil {
		http.Error(w, "page unavailable", http.StatusInternalServerError)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}
