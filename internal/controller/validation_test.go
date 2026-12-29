package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// These tests check the CRDs' validation rules and defaults against a real API
// server.

func TestCloudInitConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*v1alpha1.CloudInitConfigSpec)
		wantErr string
	}{
		{name: "valid", mutate: func(*v1alpha1.CloudInitConfigSpec) {}},
		{
			name:    "name and vmid",
			mutate:  func(s *v1alpha1.CloudInitConfigSpec) { s.Template.VMID = ptr(int32(9000)) },
			wantErr: "set exactly one of name or vmid",
		},
		{
			name:    "neither name nor vmid",
			mutate:  func(s *v1alpha1.CloudInitConfigSpec) { s.Template.Name = "" },
			wantErr: "set exactly one of name or vmid",
		},
		{
			name:    "userData without header",
			mutate:  func(s *v1alpha1.CloudInitConfigSpec) { s.UserData = "packages: [htop]" },
			wantErr: "must be a cloud-config document",
		},
		{
			name:    "invalid tag",
			mutate:  func(s *v1alpha1.CloudInitConfigSpec) { s.Tags = []string{"Has Space"} },
			wantErr: "spec.tags[0]",
		},
		{
			name: "invalid API server endpoint",
			mutate: func(s *v1alpha1.CloudInitConfigSpec) {
				s.Kubernetes = &v1alpha1.KubernetesJoin{APIServerEndpoint: "https://10.0.0.1:6443"}
			},
			wantErr: "spec.kubernetes.apiServerEndpoint",
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cic := validCloudInitConfig(fmt.Sprintf("validation-cic-%d", i))
			tt.mutate(&cic.Spec)
			err := k8sClient.Create(context.Background(), cic)
			if err == nil {
				t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), cic) })
			}
			checkCreateErr(t, err, tt.wantErr)
		})
	}
}

func TestCloudInitConfigDefaults(t *testing.T) {
	cic := validCloudInitConfig("defaults-cic")
	cic.Spec.Kubernetes = &v1alpha1.KubernetesJoin{}
	create(t, cic)

	if cic.Spec.Network.Bridge != "vmbr0" || cic.Spec.Network.Model != "virtio" {
		t.Errorf("network defaults = %+v, want bridge vmbr0 and model virtio", cic.Spec.Network)
	}
	if cic.Spec.Kubernetes.TokenTTL == nil || cic.Spec.Kubernetes.TokenTTL.Duration != time.Hour {
		t.Errorf("kubernetes.tokenTTL = %v, want 1h", cic.Spec.Kubernetes.TokenTTL)
	}
}

func TestVMNodePoolValidation(t *testing.T) {
	tests := []struct {
		name         string
		nodePoolName string
		mutate       func(*v1alpha1.VMNodePoolSpec)
		wantErr      string
	}{
		{
			name:         "name with dots",
			nodePoolName: "web.example",
			mutate:       func(*v1alpha1.VMNodePoolSpec) {},
			wantErr:      "must be a DNS label of at most 57 characters",
		},
		{
			name:         "name too long",
			nodePoolName: strings.Repeat("a", 58),
			mutate:       func(*v1alpha1.VMNodePoolSpec) {},
			wantErr:      "must be a DNS label of at most 57 characters",
		},
		{name: "valid", mutate: func(*v1alpha1.VMNodePoolSpec) {}},
		{
			name: "replicas above maxVMs",
			mutate: func(s *v1alpha1.VMNodePoolSpec) {
				s.Replicas = ptr(int32(3))
				s.Limits = &v1alpha1.Limits{MaxVMs: ptr(int32(2))}
			},
			wantErr: "replicas must not exceed limits.maxVMs",
		},
		{
			name:    "scaling without maxVMs",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Scaling = &v1alpha1.Scaling{PendingPods: true} },
			wantErr: "scaling.pendingPods needs limits.maxVMs",
		},
		{
			name:   "scaling turned off without maxVMs",
			mutate: func(s *v1alpha1.VMNodePoolSpec) { s.Scaling = &v1alpha1.Scaling{} },
		},
		{
			name:    "negative replicas",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Replicas = ptr(int32(-1)) },
			wantErr: "spec.replicas",
		},
		{
			name:    "repair too soon",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Repair = &v1alpha1.Repair{After: "30s"} },
			wantErr: "must be at least 1m",
		},
		{
			name:    "repair after no duration",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Repair = &v1alpha1.Repair{After: "soon"} },
			wantErr: "spec.repair.after",
		},
		{
			name:    "failover.after is too short",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Failover = &v1alpha1.Failover{After: "30s"} },
			wantErr: "must be at least 1m",
		},
		{
			name:    "failover.maxNodes",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Failover = &v1alpha1.Failover{MaxNodes: -1} },
			wantErr: "spec.failover.maxNodes",
		},
		{
			name:    "repair.maxUnhealthy",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Repair = &v1alpha1.Repair{MaxUnhealthy: "half"} },
			wantErr: "spec.repair.maxUnhealthy",
		},
		{
			name:    "invalid consolidateAfter",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Disruption.ConsolidateAfter = "5 minutes" },
			wantErr: "spec.disruption.consolidateAfter",
		},
		{
			name:    "vmNames that aren't DNS labels",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNames = []string{"Worker_4"} },
			wantErr: "spec.vmNames[0]",
		},
		{
			name:    "vmNamePrefix that ends with a dash",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNamePrefix = "worker-" },
			wantErr: "spec.vmNamePrefix",
		},
		{
			name: "vmNameTemplate with every placeholder",
			mutate: func(s *v1alpha1.VMNodePoolSpec) {
				s.VMNameTemplate = "{pool}-{config}-{cpu}-{memory}x{proxmoxNode}{vmid}-{random}"
			},
		},
		{
			name:   "vmNameTemplate with the address",
			mutate: func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate = "{ip}-worker-{random}" },
		},
		{
			name:   "vmNameTemplate that is one placeholder",
			mutate: func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate = "{random}" },
		},
		{
			name:    "vmNameTemplate with the same name for all",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate = "{pool}-{proxmoxNode}" },
			wantErr: "needs {random}, {vmid} or {ip}",
		},
		{
			name:    "vmNameTemplate with an unknown placeholder",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate = "{zone}-{random}" },
			wantErr: "spec.vmNameTemplate",
		},
		{
			name:    "vmNameTemplate in upper case",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate = "Worker-{random}" },
			wantErr: "spec.vmNameTemplate",
		},
		{
			name:    "vmNameTemplate that ends with a dash",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate = "{random}-" },
			wantErr: "spec.vmNameTemplate",
		},
		{
			name:    "vmNameTemplate with an open brace",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate = "{random}-{pool" },
			wantErr: "spec.vmNameTemplate",
		},
		{
			name:    "vmNameTemplate and vmNamePrefix",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.VMNameTemplate, s.VMNamePrefix = "{random}", "worker" },
			wantErr: "set only one of vmNamePrefix and vmNameTemplate",
		},
		{
			name:   "no role",
			mutate: func(s *v1alpha1.VMNodePoolSpec) { s.Kubernetes = &v1alpha1.KubernetesNode{Role: ptr("")} },
		},
		{
			name:    "control plane role",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Kubernetes = &v1alpha1.KubernetesNode{Role: ptr("control-plane")} },
			wantErr: "control-plane and master are for control plane nodes",
		},
		{
			name:    "role that is no label",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.Kubernetes = &v1alpha1.KubernetesNode{Role: ptr("a/b")} },
			wantErr: "spec.kubernetes.role",
		},
		{
			name:    "no config name",
			mutate:  func(s *v1alpha1.VMNodePoolSpec) { s.CloudInitConfigRef.Name = "" },
			wantErr: "spec.cloudInitConfigRef.name",
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodePool := validVMNodePool(fmt.Sprintf("validation-vmnp-%d", i), "any")
			if tt.nodePoolName != "" {
				nodePool.Name = tt.nodePoolName
			}
			tt.mutate(&nodePool.Spec)
			err := k8sClient.Create(context.Background(), nodePool)
			if err == nil {
				t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), nodePool) })
			}
			checkCreateErr(t, err, tt.wantErr)
		})
	}
}

func TestVMNodePoolDefaults(t *testing.T) {
	nodePool := validVMNodePool("defaults-vmnp", "any")
	nodePool.Spec.VM.Cores = 0
	nodePool.Spec.Repair = &v1alpha1.Repair{}
	create(t, nodePool)

	s := nodePool.Spec
	if s.Replicas == nil || *s.Replicas != 0 {
		t.Errorf("replicas = %v, want 0", s.Replicas)
	}
	if s.VM.Cores != 2 {
		t.Errorf("vm.cores = %d, want 2", s.VM.Cores)
	}
	if s.VM.StartOnBoot == nil || !*s.VM.StartOnBoot {
		t.Errorf("vm.startOnBoot = %v, want true", s.VM.StartOnBoot)
	}
	if s.Repair == nil || s.Repair.After != "10m" || s.Repair.MaxUnhealthy != "40%" {
		t.Errorf("repair = %+v, want 10m and 40%%", s.Repair)
	}
	if s.Disruption.ConsolidateAfter != "5m" {
		t.Errorf("disruption.consolidateAfter = %q, want 5m", s.Disruption.ConsolidateAfter)
	}
}

func checkCreateErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Fatalf("create failed: %v", err)
	case want != "" && err == nil:
		t.Fatalf("create succeeded, want an error containing %q", want)
	case want != "" && !strings.Contains(err.Error(), want):
		t.Fatalf("create error = %v, want it to contain %q", err, want)
	}
}

func validCloudInitConfig(name string) *v1alpha1.CloudInitConfig {
	return &v1alpha1.CloudInitConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.CloudInitConfigSpec{
			Template:   v1alpha1.TemplateSelector{Name: "ubuntu-24.04"},
			Storage:    "local-lvm",
			ISOStorage: "local",
		},
	}
}

func validVMNodePool(name, config string) *v1alpha1.VMNodePool {
	return &v1alpha1.VMNodePool{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.VMNodePoolSpec{
			CloudInitConfigRef: v1alpha1.CloudInitConfigReference{Name: config},
			VM:                 v1alpha1.VMSpec{Cores: 2, Memory: resource.MustParse("2Gi")},
		},
	}
}
