// The web page of the operator: a map of the Proxmox cluster that only reads. It runs apart
// from the operator, so that a problem here can't affect VMs.
package main

import (
	"context"
	"encoding/json"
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

	"go.uber.org/zap/zapcore"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
	"github.com/Ken501/proxmox-operator/internal/ui"
)

// version is set at build time.
var version = "dev"

func main() {
	var port int
	var operator bool
	var probeAddr, pool, scopes, groups, actionGroups string
	var signIn ui.SignInConfig
	flag.IntVar(&port, "port", 8082, "Port of the page. Without --oidc-issuer or --dex-address it listens on 127.0.0.1 only, for kubectl port-forward.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8083", "Address the health probe binds to.")
	flag.StringVar(&pool, "proxmox-pool", "proxmox-operator", "Proxmox resource pool of the operator, whose VMs are marked.")
	flag.BoolVar(&operator, "operator-resources", false, "Show the operator's VMNodePools and HostConfigs too, which it reads from Kubernetes.")
	flag.StringVar(&signIn.Issuer, "oidc-issuer", "", "URL of the OpenID Connect provider that people sign in with. Empty has no sign-in.")
	flag.StringVar(&signIn.DexAddress, "dex-address", "", "Address of the chart's own Dex in the cluster, for example http://dex:5556, in place of --oidc-issuer. The page passes /dex on to it.")
	flag.StringVar(&signIn.URL, "url", "", "Address that people open the page at, for example https://proxmox.example.com. Needed for signing in.")
	flag.StringVar(&signIn.ClientID, "oidc-client-id", "", "Client ID of the page at the provider. The secret is in $OIDC_CLIENT_SECRET.")
	flag.StringVar(&signIn.CAFile, "oidc-ca-file", "", "PEM file of CAs to trust for the provider, besides the system ones.")
	flag.StringVar(&signIn.GroupsClaim, "oidc-groups-claim", "groups", "Claim of the ID token that has the groups.")
	flag.StringVar(&scopes, "oidc-scopes", "profile,groups", "Scopes to ask for besides openid, separated by commas.")
	flag.StringVar(&groups, "allowed-groups", "[]", "Groups that may see the page: a JSON list. Needed for signing in.")
	flag.StringVar(&actionGroups, "action-groups", "[]", "Groups that may also take actions: a JSON list. Empty lets nobody. It needs signing in. With --operator-resources they may replace VMs and run HostConfigs again, and with a token in $PROXMOX_ACTIONS_TOKEN_ID and $PROXMOX_ACTIONS_TOKEN_SECRET start and stop guests.")
	// The errors name what failed; a stack trace adds nothing.
	opts := zap.Options{StacktraceLevel: zapcore.PanicLevel}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	log := zap.New(zap.UseFlagOptions(&opts)).WithName("ui")

	insecure, _ := strconv.ParseBool(os.Getenv("PROXMOX_INSECURE_SKIP_VERIFY"))
	cfg := proxmox.Config{
		URL:          os.Getenv("PROXMOX_URL"),
		FallbackURLs: strings.FieldsFunc(os.Getenv("PROXMOX_FALLBACK_URLS"), func(r rune) bool { return r == ',' }),
		TokenID:      os.Getenv("PROXMOX_TOKEN_ID"), TokenSecret: os.Getenv("PROXMOX_TOKEN_SECRET"),
		CAFile: os.Getenv("PROXMOX_CA_FILE"), InsecureSkipVerify: insecure, Timeout: 10 * time.Second,
	}
	pve, err := proxmox.NewClient(cfg)
	if err != nil {
		log.Error(err, "invalid Proxmox configuration")
		os.Exit(1)
	}

	var kube client.Client
	if operator {
		if kube, err = newKube(); err != nil {
			log.Error(err, "can't use Kubernetes")
			os.Exit(1)
		}
	}

	// Without sign-in, nothing outside the pod may reach the page.
	bind := "127.0.0.1"
	var gate *ui.SignIn
	if signIn.Issuer != "" || signIn.DexAddress != "" {
		signIn.ClientSecret = os.Getenv("OIDC_CLIENT_SECRET")
		signIn.Scopes = strings.FieldsFunc(scopes, func(r rune) bool { return r == ',' })
		if err := json.Unmarshal([]byte(groups), &signIn.Groups); err != nil {
			log.Error(err, "invalid --allowed-groups")
			os.Exit(1)
		}
		if err := json.Unmarshal([]byte(actionGroups), &signIn.ActionGroups); err != nil {
			log.Error(err, "invalid --action-groups")
			os.Exit(1)
		}
		if gate, err = ui.NewSignIn(signIn, log); err != nil {
			log.Error(err, "invalid sign-in configuration")
			os.Exit(1)
		}
		bind = ""
	}

	// A nil client in the interface would look like one that is there.
	var lister ui.Lister
	if kube != nil {
		lister = kube
	}
	page := ui.NewServer(pve, pool, lister, gate, log)
	if len(signIn.ActionGroups) > 0 {
		actionsToken := os.Getenv("PROXMOX_ACTIONS_TOKEN_ID")
		if gate == nil || kube == nil && actionsToken == "" {
			log.Error(errors.New("they need signing in, and --operator-resources or a Proxmox token of their own"), "actions can't be allowed")
			os.Exit(1)
		}
		if kube != nil {
			page.AllowActions(kube)
		}
		if actionsToken != "" {
			cfg.TokenID, cfg.TokenSecret = actionsToken, os.Getenv("PROXMOX_ACTIONS_TOKEN_SECRET")
			power, err := proxmox.NewClient(cfg)
			if err != nil {
				log.Error(err, "invalid Proxmox token for actions")
				os.Exit(1)
			}
			page.AllowPower(power)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	probes := http.NewServeMux()
	probes.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	servers := []*http.Server{
		newServer(net.JoinHostPort(bind, strconv.Itoa(port)), page.Handler()),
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

// newKube returns a client that keeps no copy of anything: the page only asks while someone looks.
func newKube() (client.Client, error) {
	cfg, err := config.GetConfig()
	if err != nil {
		return nil, err
	}
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), v1alpha1.AddToScheme(scheme)); err != nil {
		return nil, err
	}
	return client.New(cfg, client.Options{Scheme: scheme})
}

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
}
