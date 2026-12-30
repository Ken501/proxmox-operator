package ui

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// timeframes are the stretches of time that Proxmox keeps, each with how long an answer about
// it is used again. Proxmox adds a value every minute to the shortest.
var timeframes = map[string]time.Duration{"hour": 30 * time.Second, "day": 5 * time.Minute, "week": 15 * time.Minute, "month": time.Hour}

// History is how a node or guest was used over time.
type History struct {
	// CPUTotal is in cores, MemoryTotal in bytes: the newest there are.
	CPUTotal    float64 `json:"cpuTotal"`
	MemoryTotal float64 `json:"memoryTotal"`
	Points      []Point `json:"points"`
}

// Point is the average use in a stretch of time. What wasn't measured is nil.
type Point struct {
	Time int64 `json:"time"` // seconds since 1970
	// CPU is in cores, Memory in bytes, the others in bytes per second.
	CPU       *float64 `json:"cpu"`
	Memory    *float64 `json:"memory"`
	NetIn     *float64 `json:"netIn"`
	NetOut    *float64 `json:"netOut"`
	DiskRead  *float64 `json:"diskRead"`
	DiskWrite *float64 `json:"diskWrite"`
}

// serveUsage answers /api/usage?item=node/pve1&time=hour, or item=guest/101. Only what is on
// the map can be asked for, so nothing from the request gets into a request to Proxmox.
func (s *Server) serveUsage(w http.ResponseWriter, r *http.Request) {
	timeframe := r.URL.Query().Get("time")
	keep, ok := timeframes[timeframe]
	if !ok {
		http.Error(w, "time must be hour, day, week or month", http.StatusBadRequest)
		return
	}
	item := r.URL.Query().Get("item")
	ask := s.usageOf(s.current(r.Context()).Map, item, timeframe)
	if ask == nil {
		http.Error(w, "this isn't on the map", http.StatusNotFound)
		return
	}
	serveKept(s, w, r, &s.usage, timeframe+" "+item, keep, func(ctx context.Context) (*History, error) {
		samples, err := ask(ctx)
		return history(samples), err
	})
}

// usageOf returns how to ask Proxmox about an item, or nil when it isn't on the map or has no
// usage.
func (s *Server) usageOf(m *Map, item, timeframe string) func(context.Context) ([]proxmox.Sample, error) {
	kind, name, _ := strings.Cut(item, "/")
	if m == nil {
		return nil
	}
	for _, n := range m.Nodes {
		if kind == "node" && n.Name == name {
			return func(ctx context.Context) ([]proxmox.Sample, error) { return s.pve.NodeUsage(ctx, n.Name, timeframe) }
		}
		for _, g := range n.Guests {
			if kind != "guest" || strconv.FormatInt(g.ID, 10) != name || g.Kind == "template" {
				continue
			}
			typ := "qemu"
			if g.Kind == "container" {
				typ = "lxc"
			}
			return func(ctx context.Context) ([]proxmox.Sample, error) {
				return s.pve.GuestUsage(ctx, n.Name, typ, g.ID, timeframe)
			}
		}
	}
	return nil
}

func history(samples []proxmox.Sample) *History {
	h := &History{Points: []Point{}}
	for _, s := range samples {
		cores, mem, memTotal := number(s.MaxCPU), number(s.Mem), number(s.MaxMem)
		if s.MemTotal != nil { // a node
			mem, memTotal = number(s.MemUsed), number(s.MemTotal)
		}
		p := Point{Time: int64(s.Time), Memory: mem, NetIn: number(s.NetIn), NetOut: number(s.NetOut), DiskRead: number(s.DiskRead), DiskWrite: number(s.DiskWrite)}
		if share := number(s.CPU); share != nil && cores != nil {
			used := *share * *cores
			p.CPU = &used
		}
		if cores != nil {
			h.CPUTotal = *cores
		}
		if memTotal != nil {
			h.MemoryTotal = *memTotal
		}
		h.Points = append(h.Points, p)
	}
	return h
}

// number leaves out what JSON can't have.
func number(f *proxmox.Float) *float64 {
	if f == nil || math.IsNaN(float64(*f)) || math.IsInf(float64(*f), 0) {
		return nil
	}
	n := float64(*f)
	return &n
}
