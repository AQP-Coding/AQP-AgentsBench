package bench

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed dashboard.html
var dashboardHTML string

//go:embed dashboard.js
var dashboardScript string

// responseSender writes a JSON/text response with the standard dashboard headers.
type responseSender func(http.ResponseWriter, int, any, string)

// Dashboard serves monitoring on loopback. Create it with NewDashboard and close
// it when monitoring ends; the zero value is not a running server.
type Dashboard struct {
	// URL is the bound loopback endpoint, including an assigned ephemeral port.
	URL            string
	server         *http.Server
	benchmarksRoot string
	catalog        *modelCatalog
	store          *Store
	send           responseSender
	launchEnabled  bool
	// allowCustomModel is the catalog model policy that /api/catalog reports and
	// the launch endpoint enforces.
	allowCustomModel bool
	csrfToken        string
	manager          *jobManager
	closeOnce        sync.Once
	closeErr         error
}

// NewDashboard starts a GET-only server bound to 127.0.0.1 with default catalog
// options. Port zero selects an ephemeral port; the caller owns Close.
func NewDashboard(store *Store, port int) (*Dashboard, error) {
	return NewDashboardWithOptions(store, port, DashboardOptions{})
}

// NewDashboardWithOptions starts the monitoring server with explicit catalog
// discovery and, when EnableLaunch is set, the opt-in launch surface.
func NewDashboardWithOptions(store *Store, port int, options DashboardOptions) (*Dashboard, error) {
	root := options.BenchmarksRoot
	if root == "" {
		root = defaultBenchmarksRoot
	}
	fetcher := options.ModelFetcher
	if fetcher == nil {
		fetcher = fetchOpenRouterModels
	}
	var csrfToken string
	if options.EnableLaunch {
		random := make([]byte, 32)
		if _, err := rand.Read(random); err != nil {
			return nil, err
		}
		csrfToken = base64.RawURLEncoding.EncodeToString(random)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	address := listener.Addr().String()
	_, actualPort, _ := net.SplitHostPort(address)
	send := func(w http.ResponseWriter, status int, body any, contentType string) {
		var data []byte
		var err error
		if s, ok := body.(string); ok {
			data = []byte(s)
		} else {
			data, err = json.Marshal(body)
		}
		if err != nil {
			status = 500
			data = []byte(`{"error":"Cannot encode response"}`)
		}
		w.Header().Set("Content-Type", contentType+"; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		w.WriteHeader(status)
		_, _ = w.Write(data)
	}
	d := &Dashboard{
		benchmarksRoot: root, catalog: newModelCatalog(fetcher), store: store,
		send: send, launchEnabled: options.EnableLaunch, csrfToken: csrfToken,
		allowCustomModel: allowCustomModel && !options.disallowCustomModel,
	}
	if options.EnableLaunch {
		d.manager = newJobManager(store, options)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "127.0.0.1:"+actualPort && r.Host != "localhost:"+actualPort {
			send(w, 403, Record{"error": "Loopback Host required"}, "application/json")
			return
		}
		switch r.Method {
		case http.MethodGet:
			d.serveGet(w, r)
		case http.MethodPost:
			if d.launchEnabled && r.URL.EscapedPath() == "/api/launch" {
				d.handleLaunch(w, r)
				return
			}
			send(w, 405, Record{"error": "Monitoring only; use CLI controls"}, "application/json")
		default:
			send(w, 405, Record{"error": "Monitoring only; use CLI controls"}, "application/json")
		}
	})
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send(w, 403, Record{"error": "Cross-origin request rejected"}, "application/json")
	}))
	server := &http.Server{Handler: protection.Handler(handler), ReadHeaderTimeout: 10 * time.Second}
	d.URL = fmt.Sprintf("http://%s", address)
	d.server = server
	go func() { _ = server.Serve(listener) }()
	return d, nil
}

// indexHTML returns the page. When launch is enabled it embeds the CSRF token
// in a meta tag the frontend reads; a read-only dashboard embeds nothing.
func (d *Dashboard) indexHTML() string {
	if !d.launchEnabled {
		return dashboardHTML
	}
	meta := `<meta name="csrf-token" content="` + html.EscapeString(d.csrfToken) + `">`
	return strings.Replace(dashboardHTML, "<title>", meta+"\n<title>", 1)
}

// serveGet handles every read-only route.
func (d *Dashboard) serveGet(w http.ResponseWriter, r *http.Request) {
	send := d.send
	path := r.URL.EscapedPath()
	switch path {
	case "/":
		send(w, 200, d.indexHTML(), "text/html")
	case "/app.js":
		send(w, 200, dashboardScript, "application/javascript")
	case "/api/runs":
		runs, err := d.store.List()
		if err != nil {
			send(w, 500, Record{"error": "Cannot read runs"}, "application/json")
			return
		}
		send(w, 200, runs, "application/json")
	case "/api/catalog":
		benchmarks, manifestModels, err := discoverCatalog(d.benchmarksRoot)
		if err != nil {
			// A missing or unreadable root yields an empty catalog rather than a 500.
			benchmarks, manifestModels = []CatalogBenchmark{}, []string{}
		}
		models, available := d.catalog.Models(r.Context(), manifestModels)
		send(w, 200, catalogResponse{
			Benchmarks:            benchmarks,
			Models:                models,
			AllowCustomModel:      d.allowCustomModel,
			LaunchEnabled:         d.launchEnabled,
			ModelCatalogAvailable: available,
		}, "application/json")
	default:
		if d.launchEnabled && strings.HasPrefix(path, "/api/jobs/") {
			d.handleJob(w, r)
			return
		}
		if !strings.HasPrefix(path, "/api/runs/") {
			send(w, 404, Record{"error": "Not found"}, "application/json")
			return
		}
		parts := strings.Split(strings.TrimPrefix(path, "/api/runs/"), "/")
		run, err := d.store.Get(parts[0])
		if err != nil {
			send(w, 404, Record{"error": "Unknown run"}, "application/json")
			return
		}
		if len(parts) == 1 {
			send(w, 200, run, "application/json")
			return
		}
		if len(parts) == 2 && parts[1] == "events" {
			events, err := d.store.Events(parts[0])
			if err != nil {
				send(w, 500, Record{"error": "Cannot read events"}, "application/json")
				return
			}
			send(w, 200, events, "application/json")
			return
		}
		send(w, 404, Record{"error": "Not found"}, "application/json")
	}
}

// Close cancels background launch jobs, waits for them with a bounded timeout,
// then shuts down the HTTP server. It is safe to call more than once.
func (d *Dashboard) Close() error {
	d.closeOnce.Do(func() {
		if d.manager != nil {
			d.manager.shutdown()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		d.closeErr = d.server.Shutdown(ctx)
	})
	return d.closeErr
}
