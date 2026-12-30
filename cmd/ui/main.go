// The web page of the operator: a map of the Proxmox cluster that only reads. It runs apart
// from the operator, so that a problem here can't affect VMs.
package main

import (
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
	"github.com/Ken501/proxmox-operator/internal/ui"
)

// version is set at build time.
var version = "dev"

func main() {
	var port int
	var probeAddr, pool string
	flag.IntVar(&port, "port", 8082, "Port of the page. It listens on the pod's own address 127.0.0.1 only, for kubectl port-forward.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8083", "Address the health probe binds to.")
	flag.StringVar(&pool, "proxmox-pool", "proxmox-operator", "Proxmox resource pool of the operator, whose VMs are marked.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	log := zap.New(zap.UseFlagOptions(&opts)).WithName("ui")

	insecure, _ := strconv.ParseBool(os.Getenv("PROXMOX_INSECURE_SKIP_VERIFY"))
	pve, err := proxmox.NewClient(proxmox.Config{
		URL:          os.Getenv("PROXMOX_URL"),
		FallbackURLs: strings.FieldsFunc(os.Getenv("PROXMOX_FALLBACK_URLS"), func(r rune) bool { return r == ',' }),
		TokenID:      os.Getenv("PROXMOX_TOKEN_ID"), TokenSecret: os.Getenv("PROXMOX_TOKEN_SECRET"),
		CAFile: os.Getenv("PROXMOX_CA_FILE"), InsecureSkipVerify: insecure, Timeout: 10 * time.Second,
	})
	if err != nil {
		log.Error(err, "invalid Proxmox configuration")
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	probes := http.NewServeMux()
	probes.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	servers := []*http.Server{
		newServer(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), ui.NewServer(pve, pool, log).Handler()),
		newServer(probeAddr, probes),
	}
	failed := make(chan error, len(servers))
	for _, s := range servers {
		go func() { failed <- s.ListenAndServe() }()
	}
	log.Info("serving the web page", "version", version, "address", servers[0].Addr)
	select {
	case err := <-failed:
		log.Error(err, "can't serve the web page")
		os.Exit(1)
	case <-ctx.Done():
	}
	end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		if err := s.Shutdown(end); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			log.Error(err, "stopping")
		}
	}
}

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
}
