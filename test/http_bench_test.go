package test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/fuse"
)

type Engines struct {
	f *fuse.Fuse
	g *gin.Engine
	n *http.ServeMux
}

func setRoute() *Engines {
	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	f := fuse.Default(cfg)
	g := gin.New()
	n := &http.ServeMux{}

	fuseNoop := func(c fuse.Context) fuse.Result {
		return fuse.Result{}
	}
	f.HTTP().GET("/ping", fuseNoop)
	f.HTTP().GET("/users/:id", fuseNoop)
	f.HTTP().GET("/api/v1/teams/:team/users/:id", fuseNoop)

	ginNoop := func(c *gin.Context) {}
	g.GET("/ping", ginNoop)
	g.GET("/users/:id", ginNoop)
	g.GET("/api/v1/teams/:team/users/:id", ginNoop)

	stdNoop := func(w http.ResponseWriter, r *http.Request) {}
	n.HandleFunc("GET /ping", stdNoop)
	n.HandleFunc("GET /users/{id}", stdNoop)
	n.HandleFunc("GET /api/v1/teams/{team}/users/{id}", stdNoop)

	return &Engines{f: f, g: g, n: n}
}

func BenchmarkHTTPTCP(b *testing.B) {
	e := setRoute()
	go e.f.Run("127.0.0.1:8080")

	ginServer := httptest.NewServer(e.g)
	b.Cleanup(ginServer.Close)

	stdServer := httptest.NewServer(e.n)
	b.Cleanup(stdServer.Close)

	client := &http.Client{Timeout: 5 * time.Second}
	b.Cleanup(client.CloseIdleConnections)

	targets := []struct{ name, baseURL string }{
		{"fuse", "http://127.0.0.1:8080"},
		{"gin", ginServer.URL},
		{"stdlib", stdServer.URL},
	}
	routes := []struct{ name, path string }{
		{"static", "/ping"},
		{"one_param", "/users/123"},
		{"multi_param", "/api/v1/teams/1/users/42"},
	}

	for _, target := range targets {
		for _, route := range routes {
			b.Run(target.name+"/"+route.name, func(b *testing.B) {
				url := target.baseURL + route.path
				for b.Loop() {
					resp, err := client.Get(url)
					if err != nil {
						b.Fatal(err)
					}
					_, readErr := io.Copy(io.Discard, resp.Body)
					closeErr := resp.Body.Close()
					if readErr != nil {
						b.Fatal(readErr)
					}
					if closeErr != nil {
						b.Fatal(closeErr)
					}
					if resp.StatusCode != http.StatusOK {
						b.Fatalf("GET %s returned HTTP %d", url, resp.StatusCode)
					}
				}
			})
		}
	}
}

func BenchmarkHTTP(b *testing.B) {
	e := setRoute()
	targets := []struct {
		name string
		h    http.Handler
	}{
		{"fuse", e.f.HTTP()},
		{"gin", e.g},
		{"stdlib", e.n},
	}
	routes := []struct{ name, path string }{
		{"static", "/ping"},
		{"one_param", "/users/123"},
		{"multi_param", "/api/v1/teams/1/users/42"},
	}

	for _, target := range targets {
		for _, route := range routes {
			b.Run(target.name+"/"+route.path, func(b *testing.B) {
				req := httptest.NewRequest(http.MethodGet, route.path, nil)
				rec := httptest.NewRecorder()
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					rec.Body.Reset()
					rec.Code = http.StatusOK
					for k := range rec.HeaderMap {
						delete(rec.HeaderMap, k)
					}
					target.h.ServeHTTP(rec, req)
				}
				b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
			})
		}
	}
}
