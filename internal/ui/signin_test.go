package ui

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

// idp is an OpenID Connect provider that can misbehave.
type idp struct {
	*httptest.Server
	key, signWith *rsa.PrivateKey
	claims        map[string]any // on top of the right ones
	nonce         string
	challenge     string
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func newIDP(t *testing.T) *idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{key: key, signWith: key}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"keys": []any{map[string]string{"kty": "RSA", "kid": "1", "alg": "RS256", "use": "sig",
			"n": b64(p.key.N.Bytes()), "e": b64(big.NewInt(int64(p.key.E)).Bytes())}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if _, secret, _ := r.BasicAuth(); r.FormValue("code") != "good" || secret != "s3cret" || b64(sum[:]) != p.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		claims := map[string]any{"iss": p.URL, "aud": "page", "sub": "42", "nonce": p.nonce, "preferred_username": "alex",
			"groups": []string{"other", "org:admins"}, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
		maps.Copy(claims, p.claims)
		body, _ := json.Marshal(claims)
		signed := b64([]byte(`{"alg":"RS256","kid":"1"}`)) + "." + b64(body)
		hash := sha256.Sum256([]byte(signed))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, p.signWith, crypto.SHA256, hash[:])
		reply(w, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": signed + "." + b64(sig)})
	})
	p.Server = httptest.NewTLSServer(mux)
	t.Cleanup(p.Close)
	return p
}

const pageHost = "proxmox.example.com"

func signInConfig(issuer string) SignInConfig {
	return SignInConfig{URL: "https://" + pageHost, Issuer: issuer, ClientID: "page", ClientSecret: "s3cret",
		Scopes: []string{"groups"}, GroupsClaim: "groups", Groups: []string{"org:admins"}}
}

// browser keeps cookies as a browser does.
type browser struct {
	h       http.Handler
	cookies map[string]string
}

func (b *browser) do(method, target string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://"+pageHost+target, nil)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	for k, v := range b.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return w
}

// begin goes to the provider and returns the state that it was given.
func (b *browser) begin(t *testing.T, p *idp) string {
	t.Helper()
	w := b.do(http.MethodGet, "/auth/login", nil)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusFound || !strings.HasPrefix(u.String(), p.URL+"/auth?") {
		t.Fatalf("login = %d to %q", w.Code, w.Header().Get("Location"))
	}
	q := u.Query()
	if q.Get("redirect_uri") != "https://"+pageHost+"/auth/callback" || q.Get("scope") != "openid groups" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("asked the provider for %v", q)
	}
	p.nonce, p.challenge = q.Get("nonce"), q.Get("code_challenge")
	return q.Get("state")
}

func newPage(t *testing.T, p *idp) (*browser, *SignIn) {
	t.Helper()
	s, err := NewSignIn(signInConfig(p.URL), logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	s.http = p.Client()
	return &browser{NewServer(example(), "", nil, s, logr.Discard()).Handler(), map[string]string{}}, s
}

func TestSignIn(t *testing.T) {
	p := newIDP(t)
	b, s := newPage(t, p)

	if w := b.do(http.MethodGet, "/", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "auth/login") || strings.Contains(w.Body.String(), "app.js") {
		t.Errorf("the page without a session = %d, want the sign-in page:\n%s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/map", "/api/usage?item=node/pve1&time=hour", "/api/ceph", "/api/hardware", "/api/tasks", "/api/backups", "/api/availability", "/api/firewall", "/api/sdn", "/api/tasklog?id=x", "/api/contents?storage=local&node=pve1", "/app.js", "/index.html", "/nothing"} {
		if w := b.do(http.MethodGet, path, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session = %d", path, w.Code)
		}
	}

	state := b.begin(t, p)
	w := b.do(http.MethodGet, "/auth/callback?code=good&state="+state, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("callback = %d %s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || !strings.HasPrefix(c.Name, "__Host-") {
			t.Errorf("cookie %+v isn't protected", c)
		}
	}
	if w := b.do(http.MethodGet, "/api/map", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"signIn":true`) {
		t.Errorf("the map with a session = %d", w.Code)
	}
	if w := b.do(http.MethodGet, "/", nil); !strings.Contains(w.Body.String(), "app.js") {
		t.Error("the page with a session isn't the map")
	}
	// The same answer again, as someone who saw the address could try.
	if w := b.do(http.MethodGet, "/auth/callback?code=good&state="+state, nil); w.Code != http.StatusBadRequest {
		t.Errorf("a used answer = %d", w.Code)
	}

	stolen := maps.Clone(b.cookies)
	if w := b.do(http.MethodPost, "/auth/logout", map[string]string{"Sec-Fetch-Site": "cross-site"}); w.Code != http.StatusForbidden {
		t.Errorf("another website signs someone out = %d", w.Code)
	}
	if w := b.do(http.MethodPost, "/auth/logout", map[string]string{"Sec-Fetch-Site": "same-origin"}); w.Code != http.StatusSeeOther {
		t.Errorf("signing out = %d", w.Code)
	}
	b.cookies = stolen
	if w := b.do(http.MethodGet, "/api/map", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("a session after signing out = %d", w.Code)
	}

	if !s.remember("x", visitor{}) {
		t.Fatal("no session")
	}
	b.cookies = map[string]string{sessionCookie: "x"}
	now := time.Now()
	s.now = func() time.Time { return now.Add(SessionLifetime - time.Minute) }
	if w := b.do(http.MethodGet, "/api/map", nil); w.Code != 200 {
		t.Errorf("shortly before the session ends = %d", w.Code)
	}
	s.now = func() time.Time { return now.Add(SessionLifetime + time.Minute) }
	if w := b.do(http.MethodGet, "/api/map", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("after the session's end = %d", w.Code)
	}
	if s.remember("y", visitor{}); len(s.sessions) != 1 {
		t.Errorf("%d sessions kept, want the old ones gone", len(s.sessions))
	}
}

func TestSignInRefuses(t *testing.T) {
	p := newIDP(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		claims map[string]any
		key    *rsa.PrivateKey
		query  string // instead of the right code and state; STATE is replaced
		forget bool   // the browser has no cookie of this sign-in
		want   int
	}{
		"not in a group":           {claims: map[string]any{"groups": []string{"org:admins2", "admins"}}, want: 403},
		"no groups":                {claims: map[string]any{"groups": nil}, want: 403},
		"groups of a wrong kind":   {claims: map[string]any{"groups": []int{1}}, want: 403},
		"signed by someone else":   {key: other, want: 502},
		"for another client":       {claims: map[string]any{"aud": "other"}, want: 502},
		"of another provider":      {claims: map[string]any{"iss": "https://evil.example.com"}, want: 502},
		"expired":                  {claims: map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}, want: 502},
		"of another sign-in":       {claims: map[string]any{"nonce": "other"}, want: 502},
		"without a nonce":          {claims: map[string]any{"nonce": ""}, want: 502},
		"a wrong code":             {query: "code=bad&state=STATE", want: 502},
		"a wrong state":            {query: "code=good&state=other", want: 400},
		"no state":                 {query: "code=good", want: 400},
		"begun in another browser": {forget: true, want: 400},
		"refused by the provider":  {query: "error=<script>&state=STATE", want: 403},
	} {
		t.Run(name, func(t *testing.T) {
			p.claims, p.signWith = tt.claims, p.key
			if tt.key != nil {
				p.signWith = tt.key
			}
			b, s := newPage(t, p)
			state := b.begin(t, p)
			if tt.forget {
				b.cookies = map[string]string{}
			}
			query := "code=good&state=STATE"
			if tt.query != "" {
				query = tt.query
			}
			w := b.do(http.MethodGet, "/auth/callback?"+strings.ReplaceAll(query, "STATE", state), nil)
			if w.Code != tt.want || len(s.sessions) != 0 || b.cookies[sessionCookie] != "" || strings.Contains(w.Body.String(), "<script>") {
				t.Errorf("= %d with %d sessions, want %d and none\n%s", w.Code, len(s.sessions), tt.want, w.Body)
			}
		})
	}
	p.claims, p.signWith = map[string]any{"groups": "org:admins"}, p.key
	b, _ := newPage(t, p)
	if w := b.do(http.MethodGet, "/auth/callback?code=good&state="+b.begin(t, p), nil); w.Code != http.StatusSeeOther {
		t.Errorf("a single group as text = %d", w.Code)
	}
}

func TestSignInProtection(t *testing.T) {
	p := newIDP(t)
	b, s := newPage(t, p)
	if w := get(b.h, "localhost:8082", "/"); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("under another name = %d", w.Code)
	}
	// The page starts before its provider, and finds it later.
	client := s.http
	s.http = &http.Client{Transport: http.NewFileTransport(http.Dir(t.TempDir()))}
	if w := b.do(http.MethodGet, "/auth/login", nil); w.Code != http.StatusBadGateway {
		t.Errorf("without the provider = %d", w.Code)
	}
	s.http = client
	b.begin(t, p)
	for range maxSessions + 1 {
		s.remember(oneMore(), visitor{})
	}
	if len(s.sessions) != maxSessions {
		t.Errorf("%d sessions, want at most %d", len(s.sessions), maxSessions)
	}
}

func oneMore() string { return rand.Text() }

func TestSignInConfig(t *testing.T) {
	for name, change := range map[string]func(*SignInConfig){
		"no groups":        func(c *SignInConfig) { c.Groups = nil },
		"an empty group":   func(c *SignInConfig) { c.Groups = []string{" "} },
		"no secret":        func(c *SignInConfig) { c.ClientSecret = "" },
		"no client":        func(c *SignInConfig) { c.ClientID = "" },
		"no claim":         func(c *SignInConfig) { c.GroupsClaim = "" },
		"page over http":   func(c *SignInConfig) { c.URL = "http://proxmox.example.com" },
		"page with a path": func(c *SignInConfig) { c.URL += "/proxmox" },
		"issuer over http": func(c *SignInConfig) { c.Issuer = "http://dex.example.com" },
		"missing CA":       func(c *SignInConfig) { c.CAFile = "missing" },
	} {
		c := signInConfig("https://dex.example.com")
		if _, err := NewSignIn(c, logr.Discard()); err != nil {
			t.Fatal(err)
		}
		change(&c)
		if _, err := NewSignIn(c, logr.Discard()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
