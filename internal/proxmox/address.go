package proxmox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/go-logr/logr"
)

const (
	// checkEvery is how long an address counts as usable after a check.
	checkEvery = 30 * time.Second
	// checkTimeout is how long a check waits for an answer.
	checkTimeout = 10 * time.Second
	// checkAgain is the pause after a check that found no usable address.
	checkAgain = 5 * time.Second
)

// addresses picks the address that requests go to. With a single one there is nothing to
// pick, and it is never checked.
type addresses struct {
	all []*url.URL
	// lock has room for one: whoever holds it may use the fields below.
	lock    chan struct{}
	current int
	// checked is when current was last found usable; zero when that is in doubt.
	checked time.Time
	// failed is when no address was usable, and why.
	failed time.Time
	why    error
	// nodes are the names of the cluster's nodes.
	nodes []string
}

func newAddresses(all []*url.URL) *addresses {
	return &addresses{all: all, lock: make(chan struct{}, 1)}
}

// address returns the address to use now. Every 30 seconds, and after a request without an
// answer, it checks that the current one still works, and otherwise moves on to the next.
func (c *Client) address(ctx context.Context) (*url.URL, error) {
	a := c.addresses
	if len(a.all) == 1 {
		return a.all[0], nil
	}
	select {
	case a.lock <- struct{}{}:
		defer func() { <-a.lock }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if time.Since(a.checked) < checkEvery {
		return a.all[a.current], nil
	}
	if time.Since(a.failed) < checkAgain {
		return nil, a.why
	}
	var why []error
	for i := range a.all {
		n := (a.current + i) % len(a.all)
		nodes, err := c.check(ctx, a.all[n], a.nodes)
		if ctx.Err() != nil {
			return nil, ctx.Err() // says nothing about the address
		}
		if refused := (*APIError)(nil); n == a.current && errors.As(err, &refused) && refused.StatusCode < http.StatusInternalServerError {
			err = nil // for example a wrong token: not the address's fault, and the request will say so
		}
		if err != nil {
			why = append(why, fmt.Errorf("%s: %w", a.all[n].Host, err))
			continue
		}
		if n != a.current {
			logr.FromContextOrDiscard(ctx).Info("using another address of the Proxmox VE API", "from", a.all[a.current].Host, "to", a.all[n].Host, "reason", errors.Join(why...).Error())
		}
		if len(nodes) > 0 {
			a.nodes = nodes
		}
		a.current, a.checked = n, time.Now()
		return a.all[n], nil
	}
	a.failed, a.why = time.Now(), fmt.Errorf("proxmox: no address of the API can be used: %w", errors.Join(why...))
	return nil, a.why
}

// doubt makes the next request check the address first, unless another one is used by now.
func (a *addresses) doubt(u *url.URL) {
	if len(a.all) == 1 {
		return
	}
	a.lock <- struct{}{}
	defer func() { <-a.lock }()
	if a.all[a.current] == u {
		a.checked = time.Time{}
	}
}

// check reports why an address can't be used: it doesn't answer, its node has lost contact
// with most of the cluster and only knows how things were, or it belongs to another
// cluster than the one with the known nodes. It returns the names of the cluster's nodes.
func (c *Client) check(ctx context.Context, u *url.URL, known []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var nodes []Resource
	if _, err := c.sendTo(ctx, u, http.MethodGet, "/cluster/resources", url.Values{"type": {string(ResourceNode)}}, &nodes); err != nil {
		return nil, err
	}
	var names []string
	online := 0
	for _, n := range nodes {
		names = append(names, n.Node)
		if n.Status == "online" {
			online++
		}
	}
	// Exactly half can be enough, with two nodes and a QDevice for example.
	if online*2 < len(nodes) {
		return nil, fmt.Errorf("it only reaches %d of the cluster's %d nodes", online, len(nodes))
	}
	if len(known) > 0 && !slices.ContainsFunc(names, func(n string) bool { return slices.Contains(known, n) }) {
		return nil, fmt.Errorf("it belongs to another Proxmox cluster, with the nodes %v instead of %v", names, known)
	}
	return names, nil
}
