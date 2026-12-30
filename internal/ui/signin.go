package ui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-logr/logr"
	"golang.org/x/oauth2"
)

const (
	// SessionLifetime is how long someone stays signed in. Their groups are read when they sign
	// in, so it is also how long someone who left a group may keep looking.
	SessionLifetime = 8 * time.Hour
	// signInLifetime is how long signing in at the provider may take.
	signInLifetime = 10 * time.Minute
	maxSessions    = 10000

	callbackPath = "/auth/callback"
	// Browsers accept cookies with this prefix only over HTTPS and for this host alone.
	sessionCookie = "__Host-session"
	signInCookie  = "__Host-signin"
)

// SignInConfig is how people sign in, with an OpenID Connect provider.
type SignInConfig struct {
	// URL is where people open the page, for example https://proxmox.example.com.
	URL string
	// Issuer is the provider's URL. It is empty with DexAddress.
	Issuer string
	// DexAddress is where the Dex of the chart is inside the cluster, for example
	// http://dex:5556. People reach it through the page, under dexPath.
	DexAddress   string
	ClientID     string
	ClientSecret string
	// Scopes are asked for besides openid.
	Scopes []string
	// GroupsClaim is the claim of the ID token that has the groups.
	GroupsClaim string
	// Groups lists who may see the page. Being in one is enough.
	Groups []string
	// ActionGroups lists who may also take actions. They may see the page too.
	ActionGroups []string
	// CAFile is a PEM file of CAs to trust for the provider, besides the system ones.
	CAFile string
}

// SignIn lets only people in who signed in and are in an allowed group.
type SignIn struct {
	cfg  SignInConfig
	host string
	http *http.Client
	// dex and dexTransport are nil without DexAddress.
	dex          *url.URL
	dexTransport http.RoundTripper
	log          logr.Logger
	now          func() time.Time

	mu       sync.Mutex
	provider *oidc.Provider
	// sessions has who is signed in, by the hash of the session's secret.
	sessions map[[sha256.Size]byte]session
}

type session struct {
	visitor
	ends time.Time
}

// visitor is someone who is signed in. The zero value is someone who may only look.
type visitor struct {
	name string
	// subject is the provider's ID of them, which unlike the name they can't choose.
	subject string
	mayAct  bool
}

type visitorKey struct{}

// visitorOf returns who made a request that protect let through.
func visitorOf(r *http.Request) visitor {
	v, _ := r.Context().Value(visitorKey{}).(visitor)
	return v
}

// NewSignIn checks cfg. It doesn't need the provider yet, so the page starts without it.
func NewSignIn(cfg SignInConfig, log logr.Logger) (*SignIn, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, errors.New("the URL of the page must look like https://proxmox.example.com, without a path")
	}
	var dex *url.URL
	if cfg.DexAddress != "" {
		if cfg.Issuer != "" {
			return nil, errors.New("an issuer and the address of Dex exclude each other")
		}
		if dex, err = url.Parse(cfg.DexAddress); err != nil || dex.Host == "" || (dex.Scheme != "http" && dex.Scheme != "https") || dex.Path != "" {
			return nil, errors.New("the address of Dex must look like http://dex:5556")
		}
		cfg.Issuer = "https://" + u.Host + dexPath
	}
	if i, err := url.Parse(cfg.Issuer); err != nil || i.Scheme != "https" || i.Host == "" {
		return nil, errors.New("the issuer must be a URL that starts with https://")
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.GroupsClaim == "" {
		return nil, errors.New("signing in needs a client ID, a client secret and the name of the groups claim")
	}
	blank := func(g string) bool { return strings.TrimSpace(g) == "" }
	cfg.Groups = slices.DeleteFunc(slices.Clone(cfg.Groups), blank)
	cfg.ActionGroups = slices.DeleteFunc(slices.Clone(cfg.ActionGroups), blank)
	if len(cfg.Groups) == 0 {
		return nil, errors.New("signing in needs at least one group that may see the page")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read the provider's CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates found in %s", cfg.CAFile)
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	s := &SignIn{
		cfg: cfg, host: u.Host, log: log, now: time.Now, sessions: map[[sha256.Size]byte]session{},
		http: &http.Client{Transport: transport, Timeout: 10 * time.Second}, dex: dex,
	}
	if dex != nil {
		s.dexTransport = transport
		s.http.Transport = dexTransport{host: u.Host, dex: dex, next: transport}
	}
	return s, nil
}

// protect lets requests through to next when they have a session. People without one get
// signInPage in place of the page.
func (s *SignIn) protect(next http.Handler, signInPage http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/login", s.login)
	mux.HandleFunc("GET "+callbackPath, s.callback)
	mux.HandleFunc("POST /auth/logout", s.logout)
	// The looks of the sign-in page; nothing about the cluster is in them.
	for _, f := range []string{"/style.css", "/icon.svg"} {
		mux.Handle("GET "+f, next)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := s.signedIn(r); !ok {
			signInPage(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		who, ok := s.signedIn(r)
		if !ok {
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), visitorKey{}, who)))
	})
	page := secure(http.NewCrossOriginProtection().Handler(mux))
	if s.dex == nil {
		return s.onlyOwnHost(page)
	}
	// Dex has pages of its own, and some providers send people back to it with a form.
	all := http.NewServeMux()
	all.Handle(dexPath+"/", s.dexProxy())
	all.Handle("/", page)
	return s.onlyOwnHost(all)
}

func (s *SignIn) onlyOwnHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Host, s.host) {
			http.Error(w, "this page has another address", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *SignIn) signedIn(r *http.Request) (visitor, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return visitor{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found, ok := s.sessions[sha256.Sum256([]byte(c.Value))]
	if !ok || !s.now().Before(found.ends) {
		return visitor{}, false
	}
	return found.visitor, true
}

func (s *SignIn) login(w http.ResponseWriter, r *http.Request) {
	conf, _, err := s.oauth(r.Context())
	if err != nil {
		s.log.Error(err, "the sign-in provider can't be used")
		s.refuse(w, http.StatusBadGateway, "The sign-in provider can't be reached at the moment.")
		return
	}
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	setCookie(w, signInCookie, strings.Join([]string{state, nonce, verifier}, "."), signInLifetime)
	http.Redirect(w, r, conf.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

func (s *SignIn) callback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(signInCookie)
	setCookie(w, signInCookie, "", -1)
	var parts []string
	if err == nil {
		parts = strings.Split(c.Value, ".")
	}
	// The answer must belong to a sign-in that this browser began.
	if len(parts) != 3 || !same(r.URL.Query().Get("state"), parts[0]) {
		s.refuse(w, http.StatusBadRequest, "This sign-in has expired or began in another browser.")
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		s.log.Info("the provider refused a sign-in", "error", short(e))
		s.refuse(w, http.StatusForbidden, "The sign-in provider refused the sign-in.")
		return
	}
	who, groups, err := s.identify(r.Context(), r.URL.Query().Get("code"), parts[1], parts[2])
	if err != nil {
		s.log.Error(err, "a sign-in failed")
		s.refuse(w, http.StatusBadGateway, "The sign-in failed. The log of the web page's pod says why.")
		return
	}
	in := func(allowed []string) bool {
		return slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(allowed, g) })
	}
	who.mayAct = in(s.cfg.ActionGroups)
	if !who.mayAct && !in(s.cfg.Groups) {
		s.log.Info("refused someone who isn't in an allowed group", "user", who.name, "groups", len(groups))
		s.refuse(w, http.StatusForbidden, "You signed in, but aren't in a group that may see this page.")
		return
	}
	secret := rand.Text() + rand.Text()
	if !s.remember(secret, who) {
		s.refuse(w, http.StatusServiceUnavailable, "Too many people are signed in at the moment.")
		return
	}
	s.log.Info("signed in", "user", who.name, "subject", who.subject, "mayAct", who.mayAct)
	setCookie(w, sessionCookie, secret, SessionLifetime)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *SignIn) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.mu.Lock()
		delete(s.sessions, sha256.Sum256([]byte(c.Value)))
		s.mu.Unlock()
	}
	setCookie(w, sessionCookie, "", -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// identify exchanges the provider's code for an ID token, checks it, and returns who it is
// about and their groups.
func (s *SignIn) identify(ctx context.Context, code, nonce, verifier string) (visitor, []string, error) {
	conf, provider, err := s.oauth(ctx)
	if err != nil {
		return visitor{}, nil, err
	}
	ctx = oidc.ClientContext(ctx, s.http)
	token, err := conf.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return visitor{}, nil, fmt.Errorf("exchange the code: %w", err)
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return visitor{}, nil, errors.New("the provider sent no ID token")
	}
	id, err := provider.Verifier(&oidc.Config{ClientID: s.cfg.ClientID, Now: s.now}).Verify(ctx, raw)
	if err != nil {
		return visitor{}, nil, err
	}
	if !same(id.Nonce, nonce) {
		return visitor{}, nil, errors.New("the ID token belongs to another sign-in")
	}
	claims := map[string]any{}
	if err := id.Claims(&claims); err != nil {
		return visitor{}, nil, err
	}
	who := id.Subject
	for _, c := range []string{"preferred_username", "name"} {
		if v, _ := claims[c].(string); v != "" {
			who = v
			break
		}
	}
	return visitor{name: short(who), subject: short(id.Subject)}, claimList(claims[s.cfg.GroupsClaim]), nil
}

// oauth returns the client's settings, and looks the provider up when that hasn't worked yet.
func (s *SignIn) oauth(ctx context.Context) (*oauth2.Config, *oidc.Provider, error) {
	s.mu.Lock()
	provider := s.provider
	s.mu.Unlock()
	if provider == nil {
		// The provider keeps this context for fetching its keys, so it must outlive the request.
		var err error
		provider, err = oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), s.http), s.cfg.Issuer)
		if err != nil {
			return nil, nil, err
		}
		s.mu.Lock()
		s.provider = provider
		s.mu.Unlock()
	}
	return &oauth2.Config{
		ClientID: s.cfg.ClientID, ClientSecret: s.cfg.ClientSecret, Endpoint: provider.Endpoint(),
		RedirectURL: "https://" + s.host + callbackPath, Scopes: append([]string{oidc.ScopeOpenID}, s.cfg.Scopes...),
	}, provider, nil
}

func (s *SignIn) remember(secret string, who visitor) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.sessions {
		if !now.Before(v.ends) {
			delete(s.sessions, k)
		}
	}
	if len(s.sessions) >= maxSessions {
		return false
	}
	s.sessions[sha256.Sum256([]byte(secret))] = session{who, now.Add(SessionLifetime)}
	return true
}

func (s *SignIn) refuse(w http.ResponseWriter, code int, text string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	// text is always one of the sentences above, never something from outside.
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Sign in</title><link rel="stylesheet" href="/style.css"><div class="signin"><h1>Not signed in</h1><p>%s</p><p><a class="button" href="/auth/login">Try again</a></p></div></html>`, text)
}

func setCookie(w http.ResponseWriter, name, value string, lifetime time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: int(lifetime.Seconds())}
	if lifetime < 0 {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// same compares secrets in constant time. Two empty ones aren't the same.
func same(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// claimList reads a claim that is a list of strings, or a single one.
func claimList(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// short limits text from outside for the log.
func short(s string) string {
	if r := []rune(s); len(r) > 100 {
		return string(r[:100])
	}
	return s
}
