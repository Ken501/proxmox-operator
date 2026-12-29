package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// Which Kubernetes version nodes get with `versions.kubernetes: Latest`.

// defaultMinAge is how long a version must have been known before nodes get it.
const defaultMinAge = 7 * 24 * time.Hour

// KubernetesVersions says which patch versions of a minor version can be installed, the oldest
// first.
type KubernetesVersions interface {
	Patches(ctx context.Context, major, minor uint) ([]int, error)
}

// followLatest keeps status.kubernetesVersions up to date. A check that fails changes nothing
// but the message: nodes keep getting the version they got before.
func (r *HostConfigReconciler) followLatest(ctx context.Context, hc *v1alpha1.HostConfig) {
	join := hc.Spec.KubeadmJoin
	if join == nil || join.Versions == nil || join.Versions.Kubernetes != v1alpha1.LatestPatch {
		hc.Status.KubernetesVersions = nil
		r.otherMinor.Delete(hc.UID)
		return
	}
	if isPaused(hc) {
		return
	}
	if hc.Status.KubernetesVersions == nil {
		hc.Status.KubernetesVersions = &v1alpha1.KubernetesVersions{}
	}
	st := hc.Status.KubernetesVersions
	before := *st
	if err := r.checkLatest(ctx, hc, st); err != nil {
		st.Message = shorten(err.Error(), 512)
		if st.Message != before.Message {
			ctrl.LoggerFrom(ctx).Info("couldn't look for new Kubernetes versions; trying again", "error", err.Error())
		}
		return
	}
	st.Message = ""
	if st.Version != before.Version {
		r.event(ctx, hc, normal, "KubernetesVersionChosen", "new nodes get Kubernetes %s", st.Version)
	}
}

func (r *HostConfigReconciler) checkLatest(ctx context.Context, hc *v1alpha1.HostConfig, st *v1alpha1.KubernetesVersions) error {
	if r.KubernetesVersions == nil {
		return errors.New("looking for new versions is turned off: set the Helm value kubernetesVersions.check")
	}
	s, err := r.ServerVersion()
	if err != nil {
		return fmt.Errorf("reading the API server's version: %w", err)
	}
	server, err := version.ParseGeneric(s)
	if err != nil {
		return fmt.Errorf("the API server's version: %w", err)
	}
	now, minAge := r.now(), defaultMinAge
	if d := hc.Spec.KubeadmJoin.Versions.MinAge; d != nil {
		minAge = d.Duration
	}
	if st.Version != "" && !sameMinor(st.Version, server) {
		// While a control plane is upgraded, its API servers have different versions.
		since, _ := r.otherMinor.LoadOrStore(hc.UID, now)
		if now.Sub(since.(time.Time)) < versionSettle {
			return fmt.Errorf("the API server has version %s now; waiting until that has been so for %s", s, versionSettle)
		}
	} else {
		r.otherMinor.Delete(hc.UID)
		due := st.CheckedAt == nil || now.Sub(st.CheckedAt.Time) >= r.CheckInterval ||
			version.MustParseGeneric(st.Version).LessThan(server) || // nodes needn't be older than the control plane
			slices.ContainsFunc(st.Waiting, func(w v1alpha1.WaitingVersion) bool { return now.Sub(w.Since.Time) >= minAge })
		if !due {
			return nil
		}
	}
	patches, err := r.KubernetesVersions.Patches(ctx, server.Major(), server.Minor())
	if err != nil {
		return err
	}
	chooseLatest(st, patches, server, now, minAge)
	r.otherMinor.Delete(hc.UID)
	return nil
}

// chooseLatest takes the newest version that has been known for minAge. patches, of the API
// server's minor version, are sorted and never empty.
func chooseLatest(st *v1alpha1.KubernetesVersions, patches []int, server *version.Version, now time.Time, minAge time.Duration) {
	name := func(patch int) string { return fmt.Sprintf("%d.%d.%d", server.Major(), server.Minor(), patch) }
	first, current := true, -1
	if st.Version != "" && sameMinor(st.Version, server) {
		first, current = false, int(version.MustParseGeneric(st.Version).Patch())
	}
	seen := map[string]metav1.Time{}
	if !first {
		for _, w := range st.Waiting {
			seen[w.Version] = w.Since
		}
	}
	since := func(patch int) metav1.Time {
		if t, ok := seen[name(patch)]; ok {
			return t
		}
		return metav1.NewTime(now.Truncate(time.Second))
	}
	chosen := patches[0]
	for i, patch := range patches {
		// The list has no dates. At the first look, a version that has a newer one counts as old
		// enough. The API server's own version always does.
		if patch <= current || patch == int(server.Patch()) || first && i < len(patches)-1 || now.Sub(since(patch).Time) >= minAge {
			chosen = patch
		}
	}
	st.Waiting = nil
	for _, patch := range patches {
		if patch > chosen {
			st.Waiting = append(st.Waiting, v1alpha1.WaitingVersion{Version: name(patch), Since: since(patch)})
		}
	}
	st.Version = name(chosen)
	st.CheckedAt = &metav1.Time{Time: now.Truncate(time.Second)}
}

func sameMinor(v string, server *version.Version) bool {
	have, err := version.ParseGeneric(v)
	return err == nil && have.Major() == server.Major() && have.Minor() == server.Minor()
}

// latestOf returns the version that Latest stands for.
func latestOf(hc *v1alpha1.HostConfig) string {
	if hc.Status.KubernetesVersions == nil {
		return ""
	}
	return hc.Status.KubernetesVersions.Version
}
