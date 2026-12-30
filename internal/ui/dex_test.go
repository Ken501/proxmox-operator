package ui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr"
)

func TestDex(t *testing.T) {
	var got *http.Request
	dex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		_, _ = io.WriteString(w, "from Dex")
	}))
	t.Cleanup(dex.Close)
	cfg := signInConfig("")
	cfg.DexAddress = dex.URL
	s, err := NewSignIn(cfg, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	if s.cfg.Issuer != "https://"+pageHost+"/dex" {
		t.Errorf("issuer = %s", s.cfg.Issuer)
	}
	b := &browser{NewServer(example(), "", nil, s, logr.Discard()).Handler(), map[string]string{sessionCookie: "secret", signInCookie: "secret2", "dex": "own"}}

	w := b.do(http.MethodGet, "/dex/auth?x=1", nil)
	if w.Body.String() != "from Dex" || got.URL.String() != "/dex/auth?x=1" {
		t.Fatalf("= %d %s, Dex got %s", w.Code, w.Body, got.URL)
	}
	if c := got.Header.Get("Cookie"); c != "dex=own" {
		t.Errorf("Dex got the cookies %q, want only its own", c)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Error("other websites may embed Dex's sign-in page")
	}
	got = nil
	if w := b.do(http.MethodGet, "/dex/../api/map", nil); got != nil || w.Body.String() == "from Dex" {
		t.Error("a path outside of Dex's reached Dex")
	}
	if w := get(b.h, "other.example.com", "/dex/auth"); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("Dex under another name = %d", w.Code)
	}
	// Some providers send people back with a form, from their own website.
	if w := b.do(http.MethodPost, "/dex/callback", map[string]string{"Sec-Fetch-Site": "cross-site"}); w.Code != 200 {
		t.Errorf("a provider's form = %d", w.Code)
	}
	for range dexForms {
		w = b.do(http.MethodPost, "/dex/auth/local/login", nil)
	}
	if w.Code != http.StatusTooManyRequests {
		t.Errorf("after %d passwords = %d", dexForms, w.Code)
	}
	if w := b.do(http.MethodGet, "/dex/auth", nil); w.Code != 200 {
		t.Errorf("looking at the sign-in page then = %d", w.Code)
	}

	// What the page itself asks goes to Dex inside the cluster, and nowhere else.
	r, err := s.http.Get("https://" + pageHost + "/dex/keys")
	if err != nil || got.URL.Path != "/dex/keys" {
		t.Fatalf("asking Dex: %v, %v", err, got.URL)
	}
	_ = r.Body.Close()
	for _, u := range []string{"https://evil.example.com/dex/keys", "https://" + pageHost + "/other"} {
		if r, err := s.http.Get(u); err == nil {
			_ = r.Body.Close()
			t.Errorf("%s was asked", u)
		}
	}
	dex.Close()
	if w := b.do(http.MethodGet, "/dex/auth", nil); w.Code != http.StatusBadGateway {
		t.Errorf("while Dex is away = %d", w.Code)
	}
}

func TestDexConfig(t *testing.T) {
	for _, c := range []SignInConfig{{Issuer: "https://dex.example.com", DexAddress: "http://dex:5556"}, {DexAddress: "dex:5556"}, {DexAddress: "http://dex:5556/dex"}} {
		cfg := signInConfig(c.Issuer)
		cfg.DexAddress = c.DexAddress
		if _, err := NewSignIn(cfg, logr.Discard()); err == nil {
			t.Errorf("%+v: accepted", c)
		}
	}
}
