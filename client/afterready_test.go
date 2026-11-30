package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// The asset middleware is built before the core exists (a second launch exits before it does):
// requests wait for it, and it's built once.
func TestAfterReadyWaitsForTheCore(t *testing.T) {
	ready := make(chan struct{})
	built := 0
	mw := func() application.Middleware {
		built++
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Core", "1")
				next.ServeHTTP(w, r)
			})
		}
	}
	h := afterReady(ready, mw)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		done <- rec
	}()
	select {
	case <-done:
		t.Fatal("a request was served before the core was ready")
	case <-time.After(100 * time.Millisecond):
	}
	if built != 0 {
		t.Fatal("the middleware was built before the core was ready")
	}
	close(ready)
	rec := <-done
	if rec.Code != http.StatusNoContent || rec.Header().Get("X-Core") != "1" {
		t.Fatalf("got %d %v", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if built != 1 || rec.Header().Get("X-Core") != "1" {
		t.Fatalf("built %d times", built)
	}
}
