package ui

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/go-logr/logr"
)

//go:embed static
var static embed.FS

// Refresh is how old an answer of Proxmox may get. However many people look at the page,
// Proxmox is asked at most once in this time.
const Refresh = 5 * time.Second

// Server answers the page's requests.
type Server struct {
	pve  Reader
	pool string
	// kube is nil when the page doesn't show the operator's resources.
	kube Lister
	// writer is nil when nobody may change anything.
	writer Writer
	// power is nil when nobody may start or stop guests.
	power Power
	log   logr.Logger
	now   func() time.Time
	// signIn is nil when the page has no sign-in and only listens on this computer.
	signIn *SignIn

	mu     sync.Mutex
	last   answer
	lastAt time.Time

	usage        kept[*History]
	contents     kept[*Contents]
	tasks        kept[[]Task]
	taskLogs     kept[*TaskLog]
	backups      kept[*Backups]
	backupLogs   backupLogs
	availability kept[*Availability]
	firewalls    kept[*Firewall]
	sdn          kept[*SDN]
	ceph         cephCache
	hardware     hardwareCache
}

// answer is what the page gets: the newest map there is, and what is wrong when it is old.
type answer struct {
	Map     *Map      `json:"map"`
	Updated time.Time `json:"updated"`
	Error   string    `json:"error,omitempty"`
	// Operator is nil when the page doesn't show the operator's resources, or can't yet.
	Operator      *Operator `json:"operator,omitempty"`
	OperatorError string    `json:"operatorError,omitempty"`
	// SignIn tells the page to offer signing out.
	SignIn bool `json:"signIn"`
	// MayAct tells it to offer this visitor the actions.
	MayAct bool `json:"mayAct"`
	// MayPower is the same for starting and stopping guests.
	MayPower bool `json:"mayPower"`
}

// NewServer returns a server for the cluster that pve reads. pool is the operator's
// resource pool. kube reads the operator's resources; it may be nil. Without signIn, the page
// only answers to this computer's own name.
func NewServer(pve Reader, pool string, kube Lister, signIn *SignIn, log logr.Logger) *Server {
	return &Server{pve: pve, pool: pool, kube: kube, signIn: signIn, log: log, now: time.Now}
}

// Handler returns the page and its API.
func (s *Server) Handler() http.Handler {
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // the directory is part of the program
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /api/map", s.serveMap)
	mux.HandleFunc("GET /api/usage", s.serveUsage)
	mux.HandleFunc("GET /api/ceph", s.serveCeph)
	mux.HandleFunc("GET /api/hardware", s.serveHardware)
	mux.HandleFunc("GET /api/contents", s.serveContents)
	mux.HandleFunc("GET /api/tasks", s.serveTasks)
	mux.HandleFunc("GET /api/tasklog", s.serveTaskLog)
	mux.HandleFunc("GET /api/backups", s.serveBackups)
	mux.HandleFunc("GET /api/availability", s.serveAvailability)
	mux.HandleFunc("GET /api/firewall", s.serveFirewall)
	mux.HandleFunc("GET /api/sdn", s.serveSDN)
	if s.writer != nil || s.power != nil {
		mux.HandleFunc("POST /api/actions", s.serveAction)
	}
	if s.signIn == nil {
		return onlyLocal(secure(mux))
	}
	return s.signIn.protect(mux, func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, files, "signin.html")
	})
}

func (s *Server) serveMap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	a := s.current(r.Context())
	a.SignIn = s.signIn != nil
	a.MayAct = s.writer != nil && visitorOf(r).mayAct
	a.MayPower = s.power != nil && visitorOf(r).mayAct
	if err := json.NewEncoder(w).Encode(a); err != nil {
		s.log.V(1).Info("the page's connection was lost", "cause", err.Error())
	}
}

func (s *Server) current(ctx context.Context) answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lastAt.IsZero() && s.now().Sub(s.lastAt) < Refresh {
		return s.last
	}
	// Others wait for this answer too, so it goes on when this visitor leaves.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	// The one doesn't wait for the other, nor does it need it.
	var o *Operator
	var kubeErr error
	var wg sync.WaitGroup
	if s.kube != nil {
		wg.Go(func() { o, kubeErr = readOperator(ctx, s.kube, s.now()) })
	}
	m, err := readMap(ctx, s.pve, s.pool)
	wg.Wait()
	s.lastAt = s.now()
	s.updateOperator(o, kubeErr)
	if err != nil {
		if s.last.Error == "" {
			s.log.Error(err, "Proxmox can't be read; the page shows what it knew before")
		}
		// The details, such as addresses, are for the log.
		s.last.Error = "Proxmox can't be read at the moment; see the log of the web page's pod"
		return s.last
	}
	if s.last.Error != "" {
		s.log.Info("Proxmox can be read again")
	}
	s.last.Map, s.last.Updated, s.last.Error = m, s.lastAt, ""
	return s.last
}

func (s *Server) updateOperator(o *Operator, err error) {
	if err != nil {
		if s.last.OperatorError == "" {
			s.log.Error(err, "Kubernetes can't be read; the page shows what it knew before")
		}
		s.last.OperatorError = "Kubernetes can't be read at the moment; see the log of the web page's pod"
		return
	}
	if s.last.OperatorError != "" {
		s.log.Info("Kubernetes can be read again")
	}
	s.last.Operator, s.last.OperatorError = o, ""
}

// onlyLocal refuses requests for other host names. The page has no sign-in and is only
// reached through a port-forward; without this check, a website could point its own name to
// this computer and read the page through the visitor's browser.
func onlyLocal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "open this page as localhost, through kubectl port-forward", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// secure lets the page load nothing but its own files, and no other page embed it.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
