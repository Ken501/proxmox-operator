package controller

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/component-helpers/storage/ephemeral"

	"github.com/Ken501/proxmox-operator/internal/fit"
)

// Where the volumes of pending pods can be used.

// noProvisioner is the provisioner of StorageClasses whose volumes somebody creates.
const noProvisioner = "kubernetes.io/no-provisioner"

// volumes returns a function that finds where a pod's volume can be used. It reads each
// object once.
func (p *pass) volumes(ctx context.Context) fit.Volumes {
	claims := once(func(key types.NamespacedName) (*corev1.PersistentVolumeClaim, error) {
		var pvc corev1.PersistentVolumeClaim
		return &pvc, p.Reader.Get(ctx, key, &pvc)
	})
	pvs := once(func(name string) (*corev1.PersistentVolume, error) {
		var pv corev1.PersistentVolume
		return &pv, p.Reader.Get(ctx, types.NamespacedName{Name: name}, &pv)
	})
	classes := once(func(name string) (*storagev1.StorageClass, error) {
		var class storagev1.StorageClass
		return &class, p.Reader.Get(ctx, types.NamespacedName{Name: name}, &class)
	})
	return func(pod *corev1.Pod, v *corev1.Volume) (fit.Volume, error) {
		name := ""
		if v.Ephemeral != nil {
			name = ephemeral.VolumeClaimName(pod, v)
		} else {
			name = v.PersistentVolumeClaim.ClaimName
		}
		wrong := func(err error) (fit.Volume, error) {
			return fit.Volume{}, fmt.Errorf("PersistentVolumeClaim %s: %w", name, err)
		}
		pvc, err := claims(types.NamespacedName{Namespace: pod.Namespace, Name: name})
		if err != nil {
			return wrong(err)
		}
		if v.Ephemeral != nil {
			if err := ephemeral.VolumeIsForPod(pod, pvc); err != nil {
				return wrong(err)
			}
		}
		if pvc.DeletionTimestamp != nil {
			return wrong(errors.New("it is being deleted"))
		}
		if pvc.Spec.VolumeName != "" {
			if pvc.Status.Phase != corev1.ClaimBound {
				return wrong(errors.New("it isn't bound yet"))
			}
			pv, err := pvs(pvc.Spec.VolumeName)
			if err != nil {
				return wrong(err)
			}
			where := fit.Volume{Name: "PersistentVolume " + pv.Name}
			if pv.Spec.NodeAffinity != nil {
				where.Nodes = pv.Spec.NodeAffinity.Required
			}
			return where, nil
		}
		if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName == "" {
			return wrong(errors.New("it isn't bound yet, and has no StorageClass"))
		}
		class, err := classes(*pvc.Spec.StorageClassName)
		if err != nil {
			return wrong(fmt.Errorf("it isn't bound yet: %w", err))
		}
		// With the other mode, the volume doesn't depend on the pod, and a node doesn't help.
		if class.VolumeBindingMode == nil || *class.VolumeBindingMode != storagev1.VolumeBindingWaitForFirstConsumer {
			return wrong(errors.New("it isn't bound yet"))
		}
		if class.Provisioner == noProvisioner {
			return wrong(fmt.Errorf("it isn't bound yet, and StorageClass %s doesn't create volumes", class.Name))
		}
		return fit.Volume{Name: "StorageClass " + class.Name, Nodes: allowedNodes(class)}, nil
	}
}

// allowedNodes selects the nodes that a StorageClass creates volumes for, nil for any.
func allowedNodes(class *storagev1.StorageClass) *corev1.NodeSelector {
	if len(class.AllowedTopologies) == 0 {
		return nil
	}
	nodes := &corev1.NodeSelector{}
	for _, t := range class.AllowedTopologies {
		var term corev1.NodeSelectorTerm
		for _, e := range t.MatchLabelExpressions {
			term.MatchExpressions = append(term.MatchExpressions, corev1.NodeSelectorRequirement{Key: e.Key, Operator: corev1.NodeSelectorOpIn, Values: e.Values})
		}
		nodes.NodeSelectorTerms = append(nodes.NodeSelectorTerms, term)
	}
	return nodes
}

// once returns a function that remembers what read returned for each key.
func once[K comparable, V any](read func(K) (V, error)) func(K) (V, error) {
	type result struct {
		value V
		err   error
	}
	known := map[K]result{}
	return func(key K) (V, error) {
		r, ok := known[key]
		if !ok {
			r.value, r.err = read(key)
			known[key] = r
		}
		return r.value, r.err
	}
}
