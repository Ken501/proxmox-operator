// Package kubeversions finds out which versions of Kubernetes can be installed on a node.
package kubeversions

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// defaultURL is where nodes install Kubernetes from. It is not a setting of a HostConfig:
	// whoever may write one could then make the operator ask any server.
	defaultURL = "https://pkgs.k8s.io/core:/stable:"
	// keep is how long an answer counts, also when it is an error.
	keep = 10 * time.Minute
	// maxSize is far more than the index of a minor version has, which is about 100 kB.
	maxSize = 8 << 20
)

// Index reads the package index that nodes install Kubernetes from.
type Index struct {
	url  string
	http *http.Client
	now  func() time.Time

	mu    sync.Mutex
	known map[string]answer
}

type answer struct {
	patches []int
	err     error
	at      time.Time
}

// New returns an Index.
func New() *Index {
	return &Index{url: defaultURL, now: time.Now, known: map[string]answer{}, http: &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return errors.New("redirected to an address without https")
			}
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}}
}

// Patches returns the patch versions of a minor version that have both kubeadm and kubelet,
// the oldest first.
func (x *Index) Patches(ctx context.Context, major, minor uint) ([]int, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	name := fmt.Sprintf("v%d.%d", major, minor)
	a, ok := x.known[name]
	if !ok || x.now().Sub(a.at) >= keep {
		a = answer{at: x.now()}
		a.patches, a.err = x.read(ctx, name)
		if ctx.Err() != nil {
			return nil, ctx.Err() // it says nothing about the server
		}
		x.known[name] = a
	}
	return slices.Clone(a.patches), a.err
}

func (x *Index) read(ctx context.Context, name string) ([]int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, x.url+"/"+name+"/deb/Packages", nil)
	if err != nil {
		return nil, err
	}
	resp, err := x.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reading the Kubernetes packages: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("reading the Kubernetes packages of %s: the server answered %d", name, resp.StatusCode)
	}
	body := &io.LimitedReader{R: resp.Body, N: maxSize}
	patches, err := parse(body, name)
	if err != nil {
		return nil, fmt.Errorf("reading the Kubernetes packages of %s: %w", name, err)
	}
	if body.N <= 0 {
		return nil, fmt.Errorf("the list of Kubernetes packages of %s is too long", name)
	}
	if len(patches) == 0 {
		return nil, fmt.Errorf("the list of Kubernetes packages has no version of %s", name)
	}
	return patches, nil
}

// packageVersion matches 1.36.4-1.1, but no release candidates.
var packageVersion = regexp.MustCompile(`^([0-9]{1,3}\.[0-9]{1,3})\.([0-9]{1,3})-[0-9]`)

// parse reads a Debian package index.
func parse(r io.Reader, name string) ([]int, error) {
	has := map[string]map[int]bool{"kubeadm": {}, "kubelet": {}}
	pkg := ""
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		line := lines.Text()
		if line == "" {
			pkg = ""
		} else if v, ok := strings.CutPrefix(line, "Package: "); ok {
			pkg = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "Version: "); ok && has[pkg] != nil {
			if m := packageVersion.FindStringSubmatch(v); m != nil && "v"+m[1] == name {
				patch, _ := strconv.Atoi(m[2])
				has[pkg][patch] = true
			}
		}
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	var patches []int
	for patch := range has["kubeadm"] {
		if has["kubelet"][patch] {
			patches = append(patches, patch)
		}
	}
	slices.Sort(patches)
	return patches, nil
}
