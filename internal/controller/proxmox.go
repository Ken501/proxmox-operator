// Package controller holds the operator's reconcilers.
package controller

import (
	"context"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// ProxmoxAPI is the part of the Proxmox client the reconcilers use. Tests replace it
// with a fake.
type ProxmoxAPI interface {
	Resources(ctx context.Context, typ proxmox.ResourceType) ([]proxmox.Resource, error)
	Storages(ctx context.Context) ([]proxmox.Storage, error)
}
