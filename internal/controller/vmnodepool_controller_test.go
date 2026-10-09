package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestVMNodePoolReconcile(t *testing.T) {
	tests := []struct {
		name        string
		configReady *bool // nil: no config
		mutate      func(*v1alpha1.VMNodePoolSpec)
		wantConfig  metav1.ConditionStatus
		wantReason  string
		wantMessage string
	}{
		{
			name:        "config missing",
			mutate:      func(*v1alpha1.VMNodePoolSpec) {},
			wantConfig:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonCloudInitConfigNotFound,
			wantMessage: "doesn't exist",
		},
		{
			name:        "config not ready",
			configReady: ptr(false),
			mutate:      func(*v1alpha1.VMNodePoolSpec) {},
			wantConfig:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonCloudInitConfigNotReady,
			wantMessage: "template missing",
		},
		{
			name:        "valid",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.Placement.Nodes = []string{"pve1", "pve3"} },
			wantConfig:  metav1.ConditionTrue,
			wantReason:  v1alpha1.ReasonProvisioning,
		},
		{
			name:        "unknown placement node",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.Placement.Nodes = []string{"pve1", "pve9"} },
			wantConfig:  metav1.ConditionTrue,
			wantReason:  v1alpha1.ReasonNodeNotFound,
			wantMessage: "pve9",
		},
		{
			name:        "memory not in whole MiB",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.VM.Memory = resource.MustParse("1000M") },
			wantConfig:  metav1.ConditionTrue,
			wantReason:  v1alpha1.ReasonInvalidSpec,
			wantMessage: "whole number of MiB",
		},
		{
			name:        "memory too small",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.VM.Memory = resource.MustParse("8Mi") },
			wantConfig:  metav1.ConditionTrue,
			wantReason:  v1alpha1.ReasonInvalidSpec,
			wantMessage: "less than the 16Mi",
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			suffix := fmt.Sprint(i)
			configName := "nodepool-config-" + suffix
			if tt.configReady != nil {
				cic := validCloudInitConfig(configName)
				create(t, cic)
				setReady(t, cic, *tt.configReady)
			}
			nodePool := validVMNodePool("reconcile-vmnp-"+suffix, configName)
			tt.mutate(&nodePool.Spec)
			create(t, nodePool)

			r := &VMNodePoolReconciler{Client: k8sClient, Proxmox: newFakeProxmox()}
			if err := reconcileOnce(t, r, nodePool.Name); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}

			var got v1alpha1.VMNodePool
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: nodePool.Name}, &got); err != nil {
				t.Fatal(err)
			}
			if c := condition(t, got.Status.Conditions, v1alpha1.ConditionCloudInitConfigReady); c.Status != tt.wantConfig {
				t.Errorf("CloudInitConfigReady = %s (%s), want %s", c.Status, c.Message, tt.wantConfig)
			}
			c := condition(t, got.Status.Conditions, v1alpha1.ConditionReady)
			if c.Status != metav1.ConditionFalse || c.Reason != tt.wantReason {
				t.Errorf("Ready = %s/%s (%s), want False/%s", c.Status, c.Reason, c.Message, tt.wantReason)
			}
			if !strings.Contains(c.Message, tt.wantMessage) {
				t.Errorf("Ready message = %q, want it to contain %q", c.Message, tt.wantMessage)
			}
		})
	}
}

// setReady sets the Ready condition of a CloudInitConfig, as its reconciler would.
func setReady(t *testing.T, cic *v1alpha1.CloudInitConfig, ready bool) {
	t.Helper()
	c := metav1.Condition{Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonReady, Message: "ok"}
	if !ready {
		c.Status, c.Reason, c.Message = metav1.ConditionFalse, v1alpha1.ReasonTemplateNotFound, "template missing"
	}
	meta.SetStatusCondition(&cic.Status.Conditions, c)
	if err := k8sClient.Status().Update(context.Background(), cic); err != nil {
		t.Fatal(err)
	}
}
