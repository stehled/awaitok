package main

import (
	"awaitok/internal/access"
	"awaitok/internal/activity"
	"awaitok/internal/catalog"
	"awaitok/internal/proposal"
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func serve(path string) error {
	reports, err := activity.NewReporter(os.Getenv("SENTRY_DSN"), version)
	if err != nil {
		return err
	}
	defer reports.Close()
	d, err := catalog.Load(path)
	if err != nil {
		return err
	}
	signers, err := d.LoadSigners()
	if err != nil {
		return err
	}
	cfg := d.Access
	dir := dataDir(path)
	store, err := proposal.Open(filepath.Join(dir, "awaitok.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.ConfigureNotifications(d); err != nil {
		return err
	}
	if err := store.ConfigureRetention(d); err != nil {
		return err
	}
	if err := store.BlockStale(d); err != nil {
		return err
	}
	mcp, err := net.Listen("tcp", cfg.MCP.Listen)
	if err != nil {
		return err
	}
	defer mcp.Close()
	ui, err := net.Listen("tcp", cfg.UI.Listen)
	if err != nil {
		return err
	}
	defer ui.Close()

	admin, err := net.Listen("tcp", d.Management.Listen)
	if err != nil {
		return err
	}
	defer admin.Close()
	api := mcpRouter()
	verifyAgent := access.Verifier(cfg, cfg.MCP)
	api.Handle("/mcp", proposal.Handler(d, store, reports, func(r *http.Request) (catalog.Principal, error) {
		p, err := verifyAgent(r)
		if err == nil {
			// Only authenticated requests for our exact public host and origin
			// reach the SDK. Address the internal handler by its loopback endpoint.
			r.Host = mcp.Addr().String()
		}
		return p, err
	}))
	review, err := proposal.Review(d, store, access.Verifier(cfg, cfg.UI))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	front := server(cfg.MCP, api, reports, "mcp", 4*time.Second, 2*time.Minute)
	back := server(cfg.UI, review, reports, "review", 8*time.Second, 15*time.Second)
	results := make(chan error, 8)
	health := &http.Server{Handler: management(ctx, store, d.Management.Metrics), ReadTimeout: 3 * time.Second, WriteTimeout: 4 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(httpDiagnostics{}, "", 0)}
	defer health.Close()
	start := func(component string, task func() error) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			err := activity.Run(task)
			if errors.Is(err, activity.ErrPanic) {
				reports.Panic(component)
			} else if err != nil && ctx.Err() == nil {
				reports.Failure(component)
			}
			results <- err
		}()
		return done
	}
	servers := []*http.Server{front, back}
	var resultListener net.Listener
	if d.ResultListen != "" {
		resultListener, err = net.Listen("tcp", d.ResultListen)
		if err != nil {
			return err
		}
		defer func() { _ = resultListener.Close() }()
	}
	if d.Files.Enabled {
		l, err := net.Listen("tcp", d.Files.Listen)
		if err != nil {
			return err
		}
		defer func() { _ = l.Close() }()
		files := &http.Server{Handler: store.Files(d), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Minute, WriteTimeout: 5 * time.Minute, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(httpDiagnostics{}, "", 0)}
		servers = append(servers, files)
		start("files", func() error { return files.Serve(l) })
	}
	if resultListener != nil {
		callback := &http.Server{Handler: store.Results(d), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 12 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(httpDiagnostics{}, "", 0)}
		servers = append(servers, callback)
		start("delivery", func() error { return callback.Serve(resultListener) })
	}
	activity.Log(slog.LevelInfo, "service", "startup", slog.String("mcp", mcp.Addr().String()), slog.String("ui", ui.Addr().String()), slog.String("management", admin.Addr().String()))
	defer activity.Log(slog.LevelInfo, "service", "shutdown")
	retentionDone := start("retention", func() error { return store.Retain(ctx) })
	notifyDone := start("notification", func() error { return store.Notify(ctx, d) })
	// Stop claims on signal, but allow a claimed request and its result to drain.
	active, cancelActive := context.WithCancel(context.Background())
	defer cancelActive()
	keys := newSigningKeys(signers)
	stopReload := keys.watch(path)
	defer stopReload()
	workerDone := start("delivery", func() error { return store.DeliverWithKeys(ctx, active, d, keys.get) })
	start("management", func() error { return health.Serve(admin) })
	start("mcp", func() error { return front.Serve(mcp) })
	start("review", func() error { return back.Serve(ui) })
	select {
	case <-ctx.Done():
	case err = <-results:
	}
	stop()
	drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	context.AfterFunc(drain, cancelActive)
	drained := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			drained <- activity.Run(func() error {
				e := srv.Shutdown(drain)
				if e != nil {
					srv.Close()
				}
				return e
			})
		}()
	}
	<-workerDone
	<-notifyDone
	<-retentionDone
	for range servers {
		err = errors.Join(err, <-drained)
	}
	return err
}

func mcpRouter() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp/{$}", func(w http.ResponseWriter, r *http.Request) {
		target := "/mcp"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	})
	return mux
}
func server(channel catalog.Channel, next http.Handler, reports *activity.Reporter, component string, read, write time.Duration) *http.Server {
	slots := make(chan struct{}, channel.Requests)
	return &http.Server{
		ErrorLog:          log.New(httpDiagnostics{}, "", 0),
		ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 16 << 10, ReadTimeout: read, WriteTimeout: write,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			activity.Log(slog.LevelDebug, "http", "request_received")
			w.Header().Set("Cache-Control", "no-store")
			origins := r.Header.Values("Origin")
			if r.Host != channel.Host || len(origins) > 1 || len(origins) == 1 && origins[0] != "https://"+channel.Host {
				http.Error(w, "forbidden", 403)
				return
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				http.Error(w, "busy", 503)
				return
			}
			const limit = 1 << 20
			if r.ContentLength > limit {
				http.Error(w, "request too large", 413)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			defer func() {
				if v := recover(); v != nil {
					if v != http.ErrAbortHandler {
						reports.Panic(component)
					}
					panic(v)
				}
			}()
			if component == "review" {
				w = reviewResponse{w, reports}
			}
			next.ServeHTTP(w, r)
		})}
}

// net/http diagnostics can contain panic values, peer data and stack traces.
type httpDiagnostics struct{}

func (httpDiagnostics) Write(p []byte) (int, error) {
	activity.Log(slog.LevelError, "http", "request_failed")
	return len(p), nil
}

// Only wrap the browser UI. MCP needs the underlying streaming writer.
type reviewResponse struct {
	http.ResponseWriter
	reports *activity.Reporter
}

func (w reviewResponse) WriteHeader(status int) {
	if status == http.StatusInternalServerError {
		activity.Log(slog.LevelError, "review", "request_failed")
		w.reports.Failure("review")
	}
	w.ResponseWriter.WriteHeader(status)
}
