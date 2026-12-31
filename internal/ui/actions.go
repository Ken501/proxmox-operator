package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// component is what the events of the page's actions come from.
const component = "proxmox-operator-ui"

// Writer changes Kubernetes objects.
type Writer interface {
	Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error
	Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error
}

// AllowActions lets people in one of the sign-in's action groups change something. Without it,
// the page has no actions. The page only ever sets the annotations that the operator acts on, so
// everything that protects nodes and pods applies as usual.
func (s *Server) AllowActions(w Writer) { s.writer = w }

// Power starts and stops guests. Its Proxmox token is another one than the Reader's.
type Power interface {
	Power(ctx context.Context, node string, vmid int, container bool, a proxmox.PowerAction) (task string, err error)
	WaitTask(ctx context.Context, task string, timeout time.Duration) error
}

// powerWait is how long the visitor waits for a start or stop. A guest that another task works on
// makes Proxmox give up after 10 seconds.
const powerWait = 13 * time.Second

// AllowPower lets the same people start and stop guests, as far as the token of p may.
func (s *Server) AllowPower(p Power) { s.power = p }

// powerActions has what a guest must be for an action of p, and the words for one that isn't.
var powerActions = map[string]struct {
	needs     State
	otherwise string
}{
	string(proxmox.PowerStart):    {Stopped, "it isn't stopped"},
	string(proxmox.PowerReboot):   {Healthy, "it isn't running"},
	string(proxmox.PowerShutdown): {Healthy, "it isn't running"},
	string(proxmox.PowerStop):     {Healthy, "it isn't running"},
}

// Things that people can do with the operator's resources.
const (
	actionReplace = "replace" // replace a VM of a VMNodePool
	actionKeep    = "keep"    // take that back
	actionRerun   = "rerun"   // run a HostConfig again on all its hosts
)

type action struct {
	Action string `json:"action"`
	// Name is the VMNodePool's, HostConfig's or guest's.
	Name string `json:"name"`
	// ID is the guest's. Proxmox gives the ID of a deleted guest to the next one, so the name must
	// be right too.
	ID int64 `json:"id"`
	// VM is the VM's name, for a VMNodePool.
	VM string `json:"vm"`
}

// refusal is why an action can't be done, in words for the visitor.
type refusal struct {
	code int
	text string
}

func (r refusal) Error() string { return r.text }

func (s *Server) serveAction(w http.ResponseWriter, r *http.Request) {
	who := visitorOf(r)
	if !who.mayAct {
		s.log.Info("refused an action: this person may only look", "user", who.name, "subject", who.subject)
		http.Error(w, "you may only look", http.StatusForbidden)
		return
	}
	// Other websites can't send this type without being asked first, and the page never agrees.
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
		http.Error(w, "send JSON", http.StatusUnsupportedMediaType)
		return
	}
	var a action
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		http.Error(w, "this isn't an action", http.StatusBadRequest)
		return
	}
	// What was begun is finished and recorded, also when the visitor leaves.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	log := s.log.WithValues("action", a.Action, "name", short(a.Name), "vm", short(a.VM), "id", a.ID, "user", who.name, "subject", who.subject)
	obj, reason, did, err := s.act(ctx, a)
	var no refusal
	switch {
	case errors.As(err, &no):
		log.Info("an action was refused", "why", no.text)
		http.Error(w, no.text, no.code)
		return
	case err != nil:
		log.Error(err, "an action failed")
		http.Error(w, "the server that has to do it didn't accept it; see the log of the web page's pod", http.StatusBadGateway)
		return
	}
	log.Info("an action was done")
	if obj == nil {
		// It was about a guest, which has no events. Proxmox has a task for it.
	} else if err := s.writer.Create(ctx, event(obj, reason, fmt.Sprintf("%s asked on the web page to %s", who.name, did), s.now())); err != nil {
		log.Error(err, "the action was done, but there is no event about it")
	}
	s.forget()
	w.WriteHeader(http.StatusNoContent)
}

// act does a, and returns the object it changed, and the reason and text for its event.
func (s *Server) act(ctx context.Context, a action) (obj client.Object, reason, did string, err error) {
	_, isPower := powerActions[a.Action]
	if isPower && s.power != nil {
		return nil, "", "", s.changePower(ctx, a)
	}
	if isPower || s.writer == nil {
		return nil, "", "", refusal{http.StatusBadRequest, "this action is turned off"}
	}
	switch a.Action {
	case actionReplace:
		obj, err = s.replace(ctx, a.Name, a.VM, true)
		return obj, "ReplaceRequested", "replace VM " + a.VM, err
	case actionKeep:
		obj, err = s.replace(ctx, a.Name, a.VM, false)
		return obj, "ReplaceTakenBack", "keep VM " + a.VM, err
	case actionRerun:
		obj, err = s.rerun(ctx, a.Name)
		return obj, "RunRequested", "run it again on all its hosts", err
	}
	return nil, "", "", refusal{http.StatusBadRequest, "there is no such action"}
}

// changePower starts or stops a guest. A start or stop is usually over when it returns. What asks
// the guest can take minutes, so it returns once Proxmox began.
func (s *Server) changePower(ctx context.Context, a action) error {
	s.forget() // what the visitor saw may be old
	now := s.current(ctx)
	if now.Map == nil || now.Error != "" {
		return refusal{http.StatusBadGateway, "Proxmox can't be read at the moment"}
	}
	for _, n := range now.Map.Nodes {
		for _, g := range n.Guests {
			if g.ID != a.ID || g.Name != a.Name || g.Kind == "template" {
				continue
			}
			want := powerActions[a.Action]
			if g.State != Healthy && g.State != Stopped {
				return refusal{http.StatusConflict, "its state doesn't allow it: " + g.Reason}
			}
			if g.State != want.needs {
				return refusal{http.StatusConflict, want.otherwise + " any more"}
			}
			task, err := s.power.Power(ctx, n.Name, int(g.ID), g.Kind == "container", proxmox.PowerAction(a.Action))
			if proxmox.IsStatus(err, http.StatusForbidden) {
				s.log.Error(err, "the token for actions may not do this")
				return refusal{http.StatusForbidden, "the page's token for actions may not do this: it needs VM.PowerMgmt on this guest"}
			}
			if err != nil {
				return err
			}
			s.log.V(1).Info("Proxmox began a task", "task", task)
			if a.Action != string(proxmox.PowerStart) && a.Action != string(proxmox.PowerStop) {
				return nil
			}
			err = s.power.WaitTask(ctx, task, powerWait)
			var failed *proxmox.TaskError
			switch {
			case errors.As(err, &failed) && proxmox.IsLocked(err):
				return refusal{http.StatusConflict, "another task still works on it, such as a restart that it doesn't answer; try again when that is over"}
			case errors.As(err, &failed):
				return refusal{http.StatusConflict, "Proxmox couldn't do it: " + short(strings.TrimPrefix(failed.Error(), "proxmox task failed: "))}
			case err != nil: // it goes on all the same
				s.log.V(1).Info("Proxmox hasn't finished the task yet", "task", task, "reason", err.Error())
			}
			return nil
		}
	}
	return refusal{http.StatusNotFound, "this guest doesn't exist any more, or isn't a VM or container"}
}

// forget makes the next visitor's page show what is new right away.
func (s *Server) forget() {
	s.mu.Lock()
	s.lastAt = time.Time{}
	s.mu.Unlock()
}

// replace adds a VM to the ones that the operator replaces, or takes it off again.
func (s *Server) replace(ctx context.Context, pool, vm string, wanted bool) (*v1alpha1.VMNodePool, error) {
	var np *v1alpha1.VMNodePool
	// The annotation has the names of other VMs too, which the operator or someone else may be
	// changing at this moment.
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var pools v1alpha1.VMNodePoolList
		if err := s.kube.List(ctx, &pools, named(pool)); err != nil {
			return err
		}
		i := slices.IndexFunc(pools.Items, func(p v1alpha1.VMNodePool) bool { return p.Name == pool })
		if i < 0 {
			return refusal{http.StatusNotFound, "this VMNodePool doesn't exist any more"}
		}
		np = &pools.Items[i]
		at := slices.IndexFunc(np.Status.VMs, func(v v1alpha1.VMStatus) bool { return v.Named(vm) })
		if at < 0 || np.Status.VMs[at].Phase == v1alpha1.VMPhaseDeleting {
			return refusal{http.StatusNotFound, "this VM is already gone or being deleted"}
		}
		if toBeReplaced(np, &np.Status.VMs[at]) == wanted {
			return refusal{http.StatusConflict, "someone else was faster: there is nothing left to do"}
		}
		names := v1alpha1.SplitNames(np.Annotations[v1alpha1.ReplaceAnnotation])
		if wanted {
			names = append(names, vm)
		} else {
			names = slices.DeleteFunc(names, np.Status.VMs[at].Named)
		}
		return s.annotate(ctx, np, v1alpha1.ReplaceAnnotation, strings.Join(names, ","))
	})
	return np, err
}

// rerun makes the operator run a HostConfig again on all its hosts.
func (s *Server) rerun(ctx context.Context, name string) (*v1alpha1.HostConfig, error) {
	var hc *v1alpha1.HostConfig
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var configs v1alpha1.HostConfigList
		if err := s.kube.List(ctx, &configs, named(name)); err != nil {
			return err
		}
		i := slices.IndexFunc(configs.Items, func(h v1alpha1.HostConfig) bool { return h.Name == name })
		if i < 0 || configs.Items[i].DeletionTimestamp != nil {
			return refusal{http.StatusNotFound, "this HostConfig doesn't exist any more"}
		}
		hc = &configs.Items[i]
		return s.annotate(ctx, hc, v1alpha1.RerunAnnotation, s.now().UTC().Format(time.RFC3339Nano))
	})
	return hc, err
}

// annotate sets an annotation, or removes it when value is empty. It changes nothing else, and
// fails when someone changed obj since it was read.
func (s *Server) annotate(ctx context.Context, obj client.Object, key, value string) error {
	before := obj.DeepCopyObject().(client.Object)
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[key] = value
	if value == "" {
		delete(annotations, key)
	}
	obj.SetAnnotations(annotations)
	err := s.writer.Patch(ctx, obj, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	if apierrors.IsNotFound(err) {
		return refusal{http.StatusNotFound, "it doesn't exist any more"}
	}
	return err
}

// toBeReplaced reports whether someone asked the operator to replace a VM, by its name.
func toBeReplaced(np *v1alpha1.VMNodePool, vm *v1alpha1.VMStatus) bool {
	return slices.ContainsFunc(v1alpha1.SplitNames(np.Annotations[v1alpha1.ReplaceAnnotation]), vm.Named)
}

func named(name string) client.ListOption { return client.MatchingFields{metav1.ObjectNameField: name} }

// event records an action where the operator's own events about obj are.
func event(obj client.Object, reason, message string, now time.Time) *corev1.Event {
	kind := "VMNodePool"
	if _, ok := obj.(*v1alpha1.HostConfig); ok {
		kind = "HostConfig"
	}
	at := metav1.NewTime(now)
	return &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "web-page-", Namespace: metav1.NamespaceDefault},
		InvolvedObject: corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: kind,
			Name: obj.GetName(), UID: obj.GetUID(), ResourceVersion: obj.GetResourceVersion()},
		Type: corev1.EventTypeNormal, Reason: reason, Message: message, Count: 1, FirstTimestamp: at, LastTimestamp: at,
		Source: corev1.EventSource{Component: component}, ReportingController: component,
	}
}
