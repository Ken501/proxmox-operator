// Command manager runs the proxmox-operator controllers.
package main

import (
	// Budgets have time zones, which then don't depend on the image.
	_ "time/tzdata"

	"context"
	"flag"
	"os"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap/zapcore"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"

	pvekitv1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/controller"
	"github.com/Ken501/proxmox-operator/internal/kubeversions"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	var (
		metricsAddr    string
		probeAddr      string
		leaderElect    bool
		resyncPeriod   time.Duration
		readyTimeout   time.Duration
		drainTimeout   time.Duration
		maxNewVMs      int
		pool           string
		vmidRange      string
		namespace      string
		ansibleImage   string
		scheduling     string
		jobPodJSON     string
		packagesJSON   string
		proxyJSON      string
		imagesJSON     string
		labelNodes     bool
		scaleForPods   bool
		buildTemplates bool
		checkAddresses bool
		notifyType     string
		notifyEvents   string
		notifyFormat   string
		notifyMore     string
		ownSecrets     string
		checkVersions  time.Duration
	)
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Address the Prometheus metrics endpoint binds to. \"0\" turns it off.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the health and readiness probes bind to.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Elect a leader, so that only one replica reconciles at a time.")
	flag.DurationVar(&resyncPeriod, "proxmox-resync-period", 5*time.Minute, "How often objects are checked against Proxmox again when nothing changed in Kubernetes.")
	flag.BoolVar(&labelNodes, "label-nodes", true, "Keep the labels and annotations of the VMs' Kubernetes nodes up to date.")
	flag.BoolVar(&scaleForPods, "scale-for-pending-pods", false, "Let VMNodePools with scaling.pendingPods add VMs for pods that can't be scheduled. The operator then reads the pods of all namespaces.")
	flag.BoolVar(&checkAddresses, "check-addresses", false, "Power off new VMs that get an address which a LoadBalancer Service or another node already has. The operator then lists the Services of all namespaces.")
	flag.BoolVar(&buildTemplates, "build-templates", false, "Build Proxmox VM templates from the cloud images in VMTemplates.")
	flag.DurationVar(&drainTimeout, "drain-timeout", controller.DefaultDrainTimeout, "How long the pods of a VM's Kubernetes node may take to leave before the VM is deleted. 0 neither drains nor deletes nodes.")
	flag.DurationVar(&readyTimeout, "vm-ready-timeout", controller.DefaultVMReadyTimeout, "How long a new VM may take to report an address before it counts as failed.")
	flag.IntVar(&maxNewVMs, "max-new-vms", controller.DefaultMaxNewVMs, "How many VMs of a VMNodePool are created and booted at the same time.")
	flag.StringVar(&pool, "proxmox-pool", "proxmox-operator", "Proxmox resource pool the operator creates its VMs in.")
	flag.StringVar(&vmidRange, "vmid-range", "", "VMIDs for new VMs, as MIN-MAX. Empty uses the next free VMID.")
	flag.StringVar(&namespace, "namespace", os.Getenv("POD_NAMESPACE"), "The operator's namespace, where HostConfigs run and find their Secrets and ConfigMaps. Defaults to $POD_NAMESPACE.")
	flag.StringVar(&ownSecrets, "own-secrets", "", "Secrets that the operator itself runs with, separated by commas. HostConfigs can't use them.")
	flag.StringVar(&ansibleImage, "ansible-image", "docker.io/alpine/ansible:2.22.1@sha256:237b8fc11082f96eb3b99d50f3113400abf2dbf43c7c610cc125748a1e229a15", "Ansible image that configures the hosts of HostConfigs.")
	flag.StringVar(&jobPodJSON, "job-pod", "{}", "Settings of the pods of HostConfig Jobs: a JSON object with imagePullPolicy, imagePullSecrets, resources and allowedImages.")
	flag.StringVar(&packagesJSON, "kubernetes-packages", "{}", "Where hosts install Kubernetes from when their HostConfig doesn't say: a JSON object with the url of an apt or dnf repository and its public key. The default is pkgs.k8s.io.")
	flag.StringVar(&proxyJSON, "proxy", "{}", "HTTP proxy that hosts install packages and pull images through when their HostConfig doesn't say: a JSON object with its url, noProxy and loginSecretRef.")
	flag.StringVar(&imagesJSON, "images", "{}", "Where containerd on hosts gets images from when their HostConfig doesn't say: a JSON object with the pause image and the mirrors of registries.")
	flag.StringVar(&scheduling, "job-scheduling", "{}", "Where HostConfig Jobs may run: a JSON object with the nodeSelector and tolerations of their pods.")
	flag.DurationVar(&checkVersions, "kubernetes-version-check-interval", 0, "How often to look for new patch versions of Kubernetes on pkgs.k8s.io, for HostConfigs with versions.kubernetes: Latest. 0 never does.")
	flag.StringVar(&notifyType, "notifications-type", "discord", "Service of the webhook in $NOTIFICATIONS_WEBHOOK_URL: notifier.")
	flag.StringVar(&notifyEvents, "notifications-events", "failures", "Which events go to the webhook: failures or all.")
	flag.StringVar(&notifyFormat, "notifications-format", "{}", "How the notifications look: a JSON object with username, avatarURL, content, title and message.")
	flag.StringVar(&notifyMore, "notifications-webhooks", "[]", "More webhooks: a JSON list of objects with name, type, events and format. The URL of the first is in $NOTIFICATIONS_WEBHOOK_URL_0, and so on.")
	// The errors name what failed; a stack trace of the framework adds nothing. The flag
	// --zap-stacktrace-level brings it back.
	opts := zap.Options{
		StacktraceLevel:      zapcore.PanicLevel,
		EncoderConfigOptions: []zap.EncoderConfigOption{func(c *zapcore.EncoderConfig) { c.EncodeLevel = encodeLevel }},
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("setup")
	log.Info("starting proxmox-operator", "version", version)

	pveConfig := proxmoxConfigFromEnv()
	if pveConfig.InsecureSkipVerify {
		log.Info("Proxmox's certificate isn't checked: anyone who can redirect the connection gets the API token. Set proxmox.caConfigMap instead of proxmox.insecureSkipVerify")
	}
	pve, err := proxmox.NewClient(pveConfig)
	if err != nil {
		log.Error(err, "invalid Proxmox configuration")
		os.Exit(1)
	}
	vmids, err := controller.ParseVMIDRange(vmidRange)
	if err != nil {
		log.Error(err, "invalid --vmid-range")
		os.Exit(1)
	}
	ctx := ctrl.SetupSignalHandler()
	checkProxmox(ctx, pve)

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(pvekitv1alpha1.AddToScheme(scheme))

	if namespace == "" {
		log.Error(nil, "--namespace or $POD_NAMESPACE is required")
		os.Exit(1)
	}
	var jobScheduling controller.JobScheduling
	if err := yaml.UnmarshalStrict([]byte(scheduling), &jobScheduling); err != nil {
		log.Error(err, "invalid --job-scheduling")
		os.Exit(1)
	}
	var jobPod controller.JobPod
	err = yaml.UnmarshalStrict([]byte(jobPodJSON), &jobPod)
	if err == nil {
		err = jobPod.Validate()
	}
	if err != nil {
		log.Error(err, "invalid --job-pod: see hostConfigs in the Helm values")
		os.Exit(1)
	}
	kubernetesPackages, err := controller.ParsePackages(packagesJSON)
	if err != nil {
		log.Error(err, "invalid --kubernetes-packages: see hostConfigs.kubernetesPackages in the Helm values")
		os.Exit(1)
	}
	proxy, err := controller.ParseProxy(proxyJSON)
	if err != nil {
		log.Error(err, "invalid --proxy: see hostConfigs.proxy in the Helm values")
		os.Exit(1)
	}
	images, err := controller.ParseImages(imagesJSON)
	if err != nil {
		log.Error(err, "invalid --images: see hostConfigs.images in the Helm values")
		os.Exit(1)
	}
	restCfg := ctrl.GetConfigOrDie()
	restCfg.WarningHandlerWithContext = debugWarnings{}
	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		// The operator may only see Jobs in its own namespace.
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&batchv1.Job{}: {Namespaces: map[string]cache.Config{namespace: {}}},
			// Only read with --scale-for-pending-pods, and then only pods without a node.
			&corev1.Pod{}: {Field: fields.OneTermEqualSelector("spec.nodeName", ""), Transform: controller.SlimPod},
		}},
		Logger:                 quietHandover(ctx, ctrl.Log),
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "proxmox-operator.pvekit.dev",
		// A replica that stops hands over at once; main returns right after.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		log.Error(err, "unable to create the manager")
		os.Exit(1)
	}

	var recorder events.EventRecorder = mgr.GetEventRecorder("proxmox-operator")
	hooks, err := webhooks(notifyType, notifyEvents, notifyFormat, notifyMore, os.Getenv)
	if err != nil {
		log.Error(err, "invalid settings for notifications")
		os.Exit(1)
	}
	for _, h := range hooks {
		// Notifications are an extra: without them, the operator still does its work.
		notifier, err := h.notifier()
		if notifier == nil {
			log.Error(err, "not sending notifications to a webhook", "webhook", h.Name)
			continue
		}
		if err != nil {
			log.Error(err, "invalid format for notifications; the messages keep the default look", "webhook", h.Name)
		}
		recorder = notifier.Recorder(recorder, scheme, h.Events == "all")
		if err := mgr.Add(notifier); err != nil {
			log.Error(err, "unable to set up the notifications")
			os.Exit(1)
		}
		log.Info("sending notifications", "webhook", h.Name, "type", h.Type, "events", h.Events)
	}

	if err := (&controller.CloudInitConfigReconciler{
		Client:         mgr.GetClient(),
		Proxmox:        pve,
		ResyncPeriod:   resyncPeriod,
		BuildTemplates: buildTemplates,
	}).SetupWithManager(mgr); err != nil {
		log.Error(err, "unable to set up the controller", "controller", "CloudInitConfig")
		os.Exit(1)
	}
	clusterID, err := clusterID(ctx, mgr.GetAPIReader())
	if err != nil {
		log.Error(err, "unable to read the cluster's identity")
		os.Exit(1)
	}
	log.Info("managing VMs", "pool", pool, "vmidRange", vmidRange, "maxNewVMs", maxNewVMs, "vmReadyTimeout", readyTimeout.String(), "drainTimeout", drainTimeout.String(), "resyncPeriod", resyncPeriod.String(), "clusterID", clusterID)
	disco, err := discovery.NewDiscoveryClientForConfig(restCfg)
	if err != nil {
		log.Error(err, "unable to create the discovery client")
		os.Exit(1)
	}
	serverVersion := func() (string, error) {
		v, err := disco.ServerVersion()
		if err != nil {
			return "", err
		}
		return v.GitVersion, nil
	}
	if err := (&controller.VMNodePoolReconciler{
		Client:         mgr.GetClient(),
		Reader:         mgr.GetAPIReader(),
		Proxmox:        pve,
		Recorder:       recorder,
		ResyncPeriod:   resyncPeriod,
		Pool:           pool,
		VMIDs:          vmids,
		ClusterID:      clusterID,
		VMReadyTimeout: readyTimeout,
		MaxNewVMs:      maxNewVMs,
		DrainTimeout:   drainTimeout,
		LabelNodes:     labelNodes,
		ScaleForPods:   scaleForPods,
		CheckAddresses: checkAddresses,
		Namespace:      namespace,
		Version:        version,
		ServerVersion:  serverVersion,
	}).SetupWithManager(mgr); err != nil {
		log.Error(err, "unable to set up the controller", "controller", "VMNodePool")
		os.Exit(1)
	}

	// "helm upgrade" doesn't add new CRDs. Without this one, the rest must still work.
	_, err = mgr.GetRESTMapper().RESTMapping(pvekitv1alpha1.GroupVersion.WithKind("VMTemplate").GroupKind(), pvekitv1alpha1.GroupVersion.Version)
	switch {
	case err == nil:
		if err := (&controller.VMTemplateReconciler{
			Client:       mgr.GetClient(),
			Reader:       mgr.GetAPIReader(),
			Proxmox:      pve,
			Recorder:     recorder,
			ResyncPeriod: resyncPeriod,
			Pool:         pool,
			VMIDs:        vmids,
			ClusterID:    clusterID,
			Enabled:      buildTemplates,
		}).SetupWithManager(mgr); err != nil {
			log.Error(err, "unable to set up the controller", "controller", "VMTemplate")
			os.Exit(1)
		}
	case !meta.IsNoMatchError(err):
		log.Error(err, "unable to look for the VMTemplate CRD")
		os.Exit(1)
	case buildTemplates:
		log.Error(err, "building templates is on, but the VMTemplate CRD isn't installed: apply the chart's CRDs")
		os.Exit(1)
	default:
		log.Info("the VMTemplate CRD isn't installed, so VMTemplates are left out: apply the chart's CRDs to use them")
	}

	var kubernetesVersions controller.KubernetesVersions
	if checkVersions > 0 {
		kubernetesVersions = kubeversions.New()
	}
	if err := (&controller.HostConfigReconciler{
		Client:             mgr.GetClient(),
		Reader:             mgr.GetAPIReader(),
		Recorder:           recorder,
		Namespace:          namespace,
		Image:              ansibleImage,
		Scheduling:         jobScheduling,
		JobPod:             jobPod,
		OwnSecrets:         strings.FieldsFunc(ownSecrets, func(r rune) bool { return r == ',' }),
		ServerVersion:      serverVersion,
		KubernetesVersions: kubernetesVersions,
		KubernetesPackages: kubernetesPackages,
		Proxy:              proxy,
		Images:             images,
		CheckInterval:      checkVersions,
		DrainTimeout:       drainTimeout,
		PodName:            os.Getenv("POD_NAME"),
		ResyncPeriod:       resyncPeriod,
	}).SetupWithManager(mgr); err != nil {
		log.Error(err, "unable to set up the controller", "controller", "HostConfig")
		os.Exit(1)
	}

	if err := controller.RegisterMetrics(metrics.Registry, mgr.GetClient(), mgr.Elected(), version); err != nil {
		log.Error(err, "unable to register the metrics")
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
		FallbackURLs:       strings.FieldsFunc(os.Getenv("PROXMOX_FALLBACK_URLS"), func(r rune) bool { return r == ',' }),
		TokenID:            os.Getenv("PROXMOX_TOKEN_ID"),
		TokenSecret:        os.Getenv("PROXMOX_TOKEN_SECRET"),
		CAFile:             os.Getenv("PROXMOX_CA_FILE"),
		InsecureSkipVerify: insecure,
		Observe:            controller.ObserveProxmoxRequest,
	}
}

// clusterID identifies this Kubernetes cluster: the UID of its kube-system
// namespace, which is unique and never changes. It is written into each VM's
// description so that clusters sharing a Proxmox pool never take each other's VMs.
func clusterID(ctx context.Context, c client.Reader) (string, error) {
	var ns corev1.Namespace
	if err := c.Get(ctx, types.NamespacedName{Name: "kube-system"}, &ns); err != nil {
		return "", err
	}
	return string(ns.UID), nil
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

// encodeLevel names the levels below debug "trace": zap would write "Level(-2)", which
// Loki and other log tools don't recognise.
func encodeLevel(l zapcore.Level, enc zapcore.PrimitiveArrayEncoder) {
	if l < zapcore.DebugLevel {
		enc.AppendString("trace")
		return
	}
	zapcore.LowercaseLevelEncoder(l, enc)
}

// debugWarnings logs the Kubernetes API's warnings, for example of admission policies, at
// debug: they come with every request they apply to.
type debugWarnings struct{}

func (debugWarnings) HandleWarningHeaderWithContext(ctx context.Context, code int, _, message string) {
	if code == 299 && message != "" {
		ctrl.LoggerFrom(ctx).V(1).Info("Kubernetes API warning: " + message)
	}
}
