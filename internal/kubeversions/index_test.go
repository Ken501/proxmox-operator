package kubeversions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const packages = `Package: kubeadm
Version: 1.36.10-1.1
Architecture: amd64
Description: x
 Version: 1.36.99-1.1

Package: kubeadm
Version: 1.36.9-1.1
Architecture: amd64

Package: kubeadm
Version: 1.36.9-1.1
Architecture: arm64

Package: kubelet
Version: 1.36.9-1.1

Package: kubelet
Version: 1.36.10-2.1

Package: kubelet
Version: 1.36.11-1.1

Package: kubeadm
Version: 1.36.12~rc.1-1.1

Package: kubelet
Version: 1.36.12~rc.1-1.1

Package: kubeadm
Version: 1.35.3-1.1

Package: kubelet
Version: 1.35.3-1.1

Package: kubectl
Version: 1.36.20-1.1
`

func testIndex(t *testing.T, h http.HandlerFunc) (*Index, *time.Time) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	x := New()
	x.url = srv.URL
	x.http.Transport = srv.Client().Transport
	now := time.Now()
	x.now = func() time.Time { return now }
	return x, &now
}

func TestPatches(t *testing.T) {
	asked := 0
	x, now := testIndex(t, func(w http.ResponseWriter, r *http.Request) {
		asked++
		switch r.URL.Path {
		case "/v1.36/deb/Packages":
			http.Redirect(w, r, "/cdn", http.StatusFound)
		case "/cdn":
			_, _ = w.Write([]byte(packages))
		default:
			http.NotFound(w, r)
		}
	})
	want := []int{9, 10} // with both packages, no release candidates, in the order of numbers
	for range 3 {
		if got, err := x.Patches(context.Background(), 1, 36); err != nil || !slices.Equal(got, want) {
			t.Fatalf("patches = %v, %v; want %v", got, err, want)
		}
	}
	if asked != 2 {
		t.Errorf("%d requests, want 2: the answer is kept", asked)
	}
	*now = now.Add(keep)
	if _, err := x.Patches(context.Background(), 1, 36); err != nil || asked != 4 {
		t.Errorf("%d requests, %v; want it asked again after %s", asked, err, keep)
	}
	for range 2 {
		if _, err := x.Patches(context.Background(), 1, 99); err == nil || !strings.Contains(err.Error(), "404") || asked != 5 {
			t.Errorf("error = %v after %d requests, want one 404", err, asked)
		}
	}
}

func TestPatchesFailing(t *testing.T) {
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		want   string
	}{
		"empty":      {func(http.ResponseWriter, *http.Request) {}, "has no version of v1.36"},
		"a web page": {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>\nhello")) }, "has no version of v1.36"},
		"cut off": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "99999")
			_, _ = w.Write([]byte(packages))
		}, "EOF"},
		"no https": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusFound)
		}, "without https"},
		"in circles": {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, r.URL.Path, http.StatusFound) }, "too many redirects"},
		"much too long": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(packages))
			_, _ = w.Write([]byte(strings.Repeat("Description: x\n", maxSize/15+1)))
		}, "too long"},
	} {
		t.Run(name, func(t *testing.T) {
			x, _ := testIndex(t, tc.answer)
			if got, err := x.Patches(context.Background(), 1, 36); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("patches = %v, %v; want an error with %q", got, err, tc.want)
			}
		})
	}
}

// A request that the operator itself gives up isn't kept as the server's answer.
func TestPatchesCancelled(t *testing.T) {
	x, _ := testIndex(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(packages)) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := x.Patches(ctx, 1, 36); err == nil {
		t.Fatal("no error")
	}
	if _, err := x.Patches(context.Background(), 1, 36); err != nil {
		t.Errorf("error = %v, want it asked again", err)
	}
}
