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
	t, err := template.New("ui").Option("missingkey=error").Funcs(template.FuncMap{"previewType": PreviewType, "asset": a.url, "integrity": func() string { return a.integrity }}).ParseFS(resources,
		"templates/layouts/*.html", "templates/components/*.html", "templates/pages/*.html")
	if err != nil {
		return nil, err
	}
	return &Renderer{templates: t, assets: a}, nil
}

// Buffer the full page so a template error cannot expose a partial form.
func (r *Renderer) Render(w http.ResponseWriter, page string, model any) {
	r.RenderStatus(w, page, model, http.StatusOK)
}

func (r *Renderer) RenderStatus(w http.ResponseWriter, page string, model any, status int) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; script-src '"+r.assets.integrity+"'; connect-src 'self'; manifest-src 'self'; object-src 'none'; require-trusted-types-for 'script'; trusted-types 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	var buf bytes.Buffer
	if err := r.templates.ExecuteTemplate(&buf, page, model); err != nil {
		http.Error(w, "page unavailable", http.StatusInternalServerError)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}
