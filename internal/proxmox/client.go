// Package proxmox is a small client for the parts of the Proxmox VE API the operator
// uses. It authenticates with an API token.
package proxmox

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
)

// Config holds what the client needs to reach the Proxmox VE API.
type Config struct {
	// URL of the API, for example https://pve.example.com:8006. A path is ignored.
	URL string
	// FallbackURLs are other addresses of the same Proxmox cluster, for when URL can't be used.
	FallbackURLs []string
	// TokenID is the API token's ID, `user@realm!token`.
	TokenID string
	// TokenSecret is the API token's secret.
	TokenSecret string
	// CAFile is a PEM file of CAs to trust besides the system ones.
	CAFile string
	// InsecureSkipVerify turns off TLS certificate verification.
	InsecureSkipVerify bool
	// Timeout of each request. Zero means 30 seconds.
	Timeout time.Duration
	// Observe, when set, is told about each request; status is 0 without an answer.
	Observe func(method string, status int, d time.Duration)
}

// Client calls the Proxmox VE API.
type Client struct {
	addresses *addresses
	auth      string
	http      *http.Client

	observe func(method string, status int, d time.Duration)
}

// NewClient checks cfg and returns a client.
func NewClient(cfg Config) (*Client, error) {
	if cfg.URL == "" {
		return nil, errors.New("proxmox: URL is required")
	}
	var bases []*url.URL
	for _, raw := range append([]string{cfg.URL}, cfg.FallbackURLs...) {
		base, err := baseURL(raw)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(bases, func(b *url.URL) bool { return *b == *base }) {
			bases = append(bases, base)
		}
	}
	if !strings.Contains(cfg.TokenID, "!") || !strings.Contains(cfg.TokenID, "@") {
		// Not printed: it's the secret when the two are mixed up.
		return nil, errors.New("proxmox: the token ID must look like user@realm!token; is it mixed up with the token secret?")
	}
	if cfg.TokenSecret == "" {
		return nil, errors.New("proxmox: token secret is required")
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec // opt-in, documented
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("proxmox: read CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("proxmox: no certificates found in %s", cfg.CAFile)
		}
		tlsConfig.RootCAs = pool
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig

	return &Client{
		addresses: newAddresses(bases),

		auth: "PVEAPIToken=" + cfg.TokenID + "=" + cfg.TokenSecret,
		http: &http.Client{
			Transport: transport, Timeout: timeout,
			// The API doesn't redirect, and the token must not go anywhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},

		observe: cfg.Observe,
	}, nil
}

// baseURL checks the address of an API and returns where its paths begin.
func baseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("proxmox: parse URL: %w", err)
	}
	// The token must not cross the network unencrypted.
	if u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return nil, fmt.Errorf("proxmox: URL %q must start with https://", u.Redacted())
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/api2/json"}, nil
}

// isLoopback reports whether host is this machine.
func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// APIError is an error response from the API.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	// Message is the reason Proxmox puts in the status line, for example
	// "Configuration file 'nodes/pve1/qemu-server/100.conf' does not exist".
	Message string
	// Errors are per-parameter validation errors.
	Errors map[string]string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("proxmox: %s %s: %d %s", e.Method, e.Path, e.StatusCode, e.Message)
	for param, err := range e.Errors {
		msg += fmt.Sprintf("; %s: %s", param, strings.TrimSpace(err))
	}
	return msg
}

// IsStatus reports whether err is an APIError with the given HTTP status code.
func IsStatus(err error, code int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == code
}

// do calls the API. GET and DELETE send params in the query string, POST and PUT as
// a form. The response's `data` field is decoded into out, which may be nil.
func (c *Client) do(ctx context.Context, method, path string, params url.Values, out any) error {
	return c.send(ctx, func(u *url.URL) (bool, error) { return c.sendTo(ctx, u, method, path, params, out) })
}

// sendTo is do for one address. It also reports whether the request may have arrived there.
func (c *Client) sendTo(ctx context.Context, u *url.URL, method, path string, params url.Values, out any) (bool, error) {
	query, contentType := "", ""
	var body io.Reader
	if len(params) > 0 {
		if method == http.MethodGet || method == http.MethodDelete {
			query = "?" + params.Encode()
		} else {
			body, contentType = strings.NewReader(params.Encode()), "application/x-www-form-urlencoded"
		}
	}
	return c.request(ctx, u, method, path, query, body, contentType, out)
}

// send runs try with the address to use. A request that never got a connection is tried
// again with the next address. Any other isn't: Proxmox may have carried it out although
// no answer came.
func (c *Client) send(ctx context.Context, try func(*url.URL) (arrived bool, err error)) error {
	for n := 1; ; n++ {
		u, err := c.address(ctx)
		if err != nil {
			return err
		}
		arrived, err := try(u)
		if err == nil || ctx.Err() != nil {
			return err
		}
		var answer *APIError
		if errors.As(err, &answer) && !strings.Contains(answer.Message, "no quorum") {
			return err
		}
		c.addresses.doubt(u)
		if arrived || n >= len(c.addresses.all) {
			return err
		}
	}
}

// request sends one request, logs it and decodes the response. path has escaped parts. The
// log never has parameters, which can be sensitive.
func (c *Client) request(ctx context.Context, u *url.URL, method, path, query string, body io.Reader, contentType string, out any) (bool, error) {
	var arrived atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { arrived.Store(true) }})
	req, err := http.NewRequestWithContext(traced, method, u.String()+path+query, body)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	start := time.Now()
	status, err := c.roundTrip(req, path, out)
	duration := time.Since(start)
	if c.observe != nil {
		c.observe(method, status, duration)
	}
	log := logr.FromContextOrDiscard(ctx).WithValues("method", method, "path", path, "status", status, "duration", duration.Round(time.Millisecond).String())
	switch {
	case err != nil:
		log.V(1).Info("Proxmox request failed", "error", err.Error())
	case method == http.MethodGet:
		log.V(2).Info("Proxmox request")
	default:
		log.V(1).Info("Proxmox request")
	}
	return arrived.Load(), err
}

// The largest responses that are read. What a guest agent answers is up to the guest, so it
// gets less: enough for hundreds of network interfaces.
const (
	maxResponse      = 32 << 20
	maxAgentResponse = 2 << 20
)

// maxMessage is how much of an error message is kept. It can come from a guest, too, and ends
// up in logs and statuses.
const maxMessage = 1024

func shorten(s string) string {
	if len(s) <= maxMessage {
		return s
	}
	return strings.ToValidUTF8(s[:maxMessage], "") + "…"
}

// roundTrip sends req and decodes the response. It returns the HTTP status, or 0 when
// there was no response.
func (c *Client) roundTrip(req *http.Request, path string, out any) (int, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("proxmox: %s %s: %w", req.Method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	limit := int64(maxResponse)
	if strings.Contains(path, "/agent/") {
		limit = maxAgentResponse
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("proxmox: %s %s: read response: %w", req.Method, path, err)
	}
	if int64(len(raw)) > limit {
		return resp.StatusCode, fmt.Errorf("proxmox: %s %s: the response is larger than %d MiB", req.Method, path, limit>>20)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		apiErr := &APIError{
			Method:     req.Method,
			Path:       path,
			StatusCode: resp.StatusCode,
			Message:    shorten(strings.TrimSpace(strings.TrimPrefix(resp.Status, fmt.Sprint(resp.StatusCode)))),
		}
		var envelope struct {
			Errors map[string]string `json:"errors"`
		}
		if json.Unmarshal(raw, &envelope) == nil {
			apiErr.Errors = envelope.Errors
		}
		return resp.StatusCode, apiErr
	}
	if out == nil {
		return resp.StatusCode, nil
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return resp.StatusCode, fmt.Errorf("proxmox: %s %s: decode response: %w", req.Method, path, err)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return resp.StatusCode, fmt.Errorf("proxmox: %s %s: decode data: %w", req.Method, path, err)
	}
	return resp.StatusCode, nil
}
