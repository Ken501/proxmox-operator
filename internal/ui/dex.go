package ui

import (
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

// dexPath is where the page passes requests on to the Dex that the chart brings. It is part
// of Dex's issuer URL, so Dex answers under the same path.
const dexPath = "/dex"

// Passwords and other forms that may be sent to Dex, by everyone together. Dex itself doesn't
// limit how often someone guesses.
const (
	dexForms     = 20
	dexFormEvery = 3 * time.Second
)

// dexTransport takes requests for the issuer straight to Dex inside the cluster, so that the
// page doesn't need to reach its own public address.
type dexTransport struct {
	host string // of the page
	dex  *url.URL
	next http.RoundTripper
}

func (t dexTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.EqualFold(r.URL.Host, t.host) || !strings.HasPrefix(r.URL.Path, dexPath+"/") {
		return nil, errors.New("not an address of Dex: " + r.URL.Redacted())
	}
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = t.dex.Scheme, t.dex.Host, t.dex.Host
	return t.next.RoundTrip(r)
}

// dexProxy passes requests under dexPath on to Dex.
func (s *SignIn) dexProxy() http.Handler {
	limit := rate.NewLimiter(rate.Every(dexFormEvery), dexForms)
	proxy := &httputil.ReverseProxy{
		Transport: s.dexTransport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(s.dex)
			// The page's sessions are none of Dex's business.
			cookies := r.In.Cookies()
			r.Out.Header.Del("Cookie")
			for _, c := range cookies {
				if c.Name != sessionCookie && c.Name != signInCookie {
					r.Out.AddCookie(c)
				}
			}
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Set("X-Content-Type-Options", "nosniff")
			r.Header.Set("Referrer-Policy", "no-referrer")
			r.Header.Add("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'; object-src 'none'")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			s.log.Error(err, "Dex can't be reached")
			s.refuse(w, http.StatusBadGateway, "The sign-in provider can't be reached at the moment.")
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !limit.Allow() {
			s.log.Info("too many sign-in forms; refusing them for a moment")
			w.Header().Set("Retry-After", "5")
			s.refuse(w, http.StatusTooManyRequests, "Too many attempts to sign in. Wait a moment.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		proxy.ServeHTTP(w, r)
	})
}
