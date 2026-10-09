// Command manager runs the proxmox-operator controllers.
package main

import (
	"context"
	"flag"
	"os"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	pvekitv1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/controller"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	var (
		metricsAddr  string
		probeAddr    string
		leaderElect  bool
		resyncPeriod time.Duration
	)
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Address the Prometheus metrics endpoint binds to. \"0\" turns it off.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the health and readiness probes bind to.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Elect a leader, so that only one replica reconciles at a time.")
	flag.DurationVar(&resyncPeriod, "proxmox-resync-period", 5*time.Minute, "How often objects are checked against Proxmox again when nothing changed in Kubernetes.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("setup")
	log.Info("starting proxmox-operator", "version", version)

	pve, err := proxmox.NewClient(proxmoxConfigFromEnv())
	if err != nil {
		log.Error(err, "invalid Proxmox configuration")
		os.Exit(1)
	}
	ctx := ctrl.SetupSignalHandler()
	checkProxmox(ctx, pve)

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(pvekitv1alpha1.AddToScheme(scheme))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "proxmox-operator.pvekit.dev",
	})
	if err != nil {
		log.Error(err, "unable to create the manager")
		os.Exit(1)
	}

	if err := (&controller.CloudInitConfigReconciler{
		Client:       mgr.GetClient(),
		Proxmox:      pve,
		ResyncPeriod: resyncPeriod,
	}).SetupWithManager(mgr); err != nil {
		log.Error(err, "unable to set up the controller", "controller", "CloudInitConfig")
		os.Exit(1)
	}
	if err := (&controller.VMNodePoolReconciler{
		Client:       mgr.GetClient(),
		Proxmox:      pve,
		ResyncPeriod: resyncPeriod,
	}).SetupWithManager(mgr); err != nil {
		log.Error(err, "unable to set up the controller", "controller", "VMNodePool")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		log.Error(err, "unable to set up the health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		log.Error(err, "unable to set up the ready check")
		os.Exit(1)
	}

	log.Info("starting the manager")
	if err := mgr.Start(ctx); err != nil {
		log.Error(err, "the manager stopped with an error")
		os.Exit(1)
	}
}

// proxmoxConfigFromEnv reads the Proxmox connection from the environment, where the
// Helm chart puts it.
func proxmoxConfigFromEnv() proxmox.Config {
	insecure, _ := strconv.ParseBool(os.Getenv("PROXMOX_INSECURE_SKIP_VERIFY"))
	return proxmox.Config{
		URL:                os.Getenv("PROXMOX_URL"),
		TokenID:            os.Getenv("PROXMOX_TOKEN_ID"),
		TokenSecret:        os.Getenv("PROXMOX_TOKEN_SECRET"),
		CAFile:             os.Getenv("PROXMOX_CA_FILE"),
		InsecureSkipVerify: insecure,
	}
}

// checkProxmox logs whether the API answers. A failure is not fatal: the
// controllers report it on each object and retry.
func checkProxmox(ctx context.Context, pve *proxmox.Client) {
	log := ctrl.Log.WithName("setup")
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	v, err := pve.Version(ctx)
	if err != nil {
		log.Error(err, "cannot reach the Proxmox VE API; retrying in the controllers")
		return
	}
	log.Info("connected to Proxmox VE", "version", v.Version)
}
