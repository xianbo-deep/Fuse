package test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/fuse"
)

func BenchmarkMiddleware(b *testing.B) {
	for _, n := range []int{0, 1, 3, 5} {
		b.Run(fmt.Sprintf("layers=%d", n), func(b *testing.B) {
			cfg := core.DefaultConfig()
			cfg.DisableDefaultMiddleware = true
			app := fuse.Default(cfg)

			for range n {
				app.Use(func(c fuse.Context) fuse.Result {
					return c.Next()
				})
			}
			app.HTTP().GET("/ping", func(c fuse.Context) fuse.Result {
				return fuse.Result{}
			})

			req := httptest.NewRequest(http.MethodGet, "/ping", nil)
			w := httptest.NewRecorder()
			engine := app.HTTP()

			b.ReportAllocs()
			for b.Loop() {
				engine.ServeHTTP(w, req)
			}
		})
	}
}
