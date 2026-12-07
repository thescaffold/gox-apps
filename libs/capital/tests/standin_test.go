package tests

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// standIn plays a provider's HTTP API for the real Stripe and Paystack providers (STR_BASE_URL,
// PSK_BASE_URL) and records what they sent.
type standIn struct {
	mu   sync.Mutex
	reqs []recorded
}

type recorded struct {
	Method, Path, Query, Auth, Idempotency, Version, Body string
}

func (r recorded) Form() url.Values {
	v, _ := url.ParseQuery(r.Body)
	return v
}

func newStandIn(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body string)) (*standIn, string) {
	t.Helper()
	s := &standIn{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"),
			Idempotency: r.Header.Get("Idempotency-Key"), Version: r.Header.Get("Stripe-Version"), Body: string(b)})
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		handle(w, r, string(b))
	}))
	t.Cleanup(srv.Close)
	return s, srv.URL
}

// last is the last request to path ("" for any).
func (s *standIn) last(method, path string) (recorded, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.reqs) - 1; i >= 0; i-- {
		r := s.reqs[i]
		if r.Method == method && (path == "" || r.Path == path || strings.HasPrefix(r.Path, path)) {
			return r, true
		}
	}
	return recorded{}, false
}

func (s *standIn) count(method, path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.reqs {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}
