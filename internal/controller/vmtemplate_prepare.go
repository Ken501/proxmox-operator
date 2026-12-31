package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// A VMTemplate with `prepare` starts its VM once before it becomes a template. The VM tells through
// its host name when cloud-init is done: that it's off could also mean that it crashed.

// descPreparation is the description key that records what a template was prepared with.
const descPreparation = "pvekit.dev/preparation"

// descISOStorage says where the ISO is that a template's VM is prepared with, also when it was
// uploaded and never attached.
const descISOStorage = "pvekit.dev/iso-storage"

const (
	// prepareTimeout is the default of the field `timeout`.
	prepareTimeout = 30 * time.Minute
	// maxPrepareError is how much of the VM's error the status shows: the last part of it.
	maxPrepareError = 600
)

// preparation identifies what the VMTemplate wants done, or is "" without `prepare`. Where the
// VM is while that happens doesn't make another template.
func preparation(vmt *v1alpha1.VMTemplate) string {
	pr := vmt.Spec.Prepare
	if pr == nil {
		return ""
	}
	disk := int64(0)
	if pr.DiskSize != nil {
		disk = pr.DiskSize.Value()
	}
	raw, _ := json.Marshal([]any{pr.UserData, disk}) // can't fail
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// checkPreparation returns what is wrong with `prepare`, or "".
func checkPreparation(pr *v1alpha1.TemplatePreparation) string {
	if pr.Memory != nil {
		if msg := validateMemory("prepare.memory", *pr.Memory); msg != "" {
			return msg
		}
	}
	if pr.DiskSize != nil && (pr.DiskSize.Value() <= 0 || pr.DiskSize.Value()%(1<<20) != 0) {
		return fmt.Sprintf("prepare.diskSize %s is not a whole number of MiB", pr.DiskSize.String())
	}
	if pr.Timeout != nil && pr.Timeout.Duration <= 0 {
		return "prepare.timeout must be more than 0"
	}
	return ""
}

func prepareISO(t *v1alpha1.BuiltTemplate, name string) string {
	return fmt.Sprintf("%stemplate-%s-%d.iso", isoPrefix, name, t.VMID)
}

// prepare takes the next step of a VM that cloud-init changes before it becomes a template.
func (p *templatePass) prepare(ctx context.Context, t *v1alpha1.BuiltTemplate, vm ownedTemplate, there bool) error {
	pr := p.vmt.Spec.Prepare
	timeout := prepareTimeout
	if pr.Timeout != nil {
		timeout = pr.Timeout.Duration
	}
	late := p.now().Sub(t.Since.Time) > timeout
	switch {
	case !there && !p.guest[t.VMID]:
		p.fail(ctx, t, "the VM is gone")
		return nil
	case late:
		p.fail(ctx, t, fmt.Sprintf("not done after %s: %s", timeout, t.Message))
		return nil
	case !there:
		return nil // its settings can't be read right now
	case vm.cfg["lock"] != "":
		t.Message = fmt.Sprintf("waiting for Proxmox lock %q", vm.cfg["lock"])
		return nil
	}
	node, vmid := t.Node, int(t.VMID)
	iso := pr.ISOStorage + ":iso/" + prepareISO(t, p.vmt.Name)
	if vm.res.Status != "running" {
		if volumeOf(vm.cfg["ide2"]) != iso {
			if err := p.setUp(ctx, t, vm.cfg, iso); err != nil {
				return p.started(ctx, t, "setting up the VM", "", err)
			}
		}
		upid, err := p.Proxmox.StartVM(ctx, node, vmid)
		return p.started(ctx, t, "starting the VM", upid, err)
	}
	host, err := p.Proxmox.GuestHostName(ctx, node, vmid)
	switch {
	case proxmox.IsForbidden(err):
		p.fail(ctx, t, fmt.Sprintf("the API token can't use the QEMU guest agent: %v", err))
	case err != nil:
		t.Message = "waiting for the VM's guest agent" // cloud-init installs it
	case host == cloudinit.PrepareFailedName:
		p.fail(ctx, t, "cloud-init failed in the VM"+p.prepareError(ctx, node, vmid))
	case host == cloudinit.PreparedName:
		p.enter(t, v1alpha1.TemplatePhaseConverting, "")
		upid, err := p.Proxmox.ShutdownVM(ctx, node, vmid, time.Minute)
		return p.started(ctx, t, "shutting the VM down", upid, err)
	default:
		t.Message = "cloud-init is at work in the VM"
	}
	return nil
}

// setUp gives the VM what it needs to be prepared.
func (p *templatePass) setUp(ctx context.Context, t *v1alpha1.BuiltTemplate, cfg proxmox.VMConfig, iso string) error {
	pr, node, vmid := p.vmt.Spec.Prepare, t.Node, int(t.VMID)
	userData, err := cloudinit.PrepareUserData(p.vmt.Name, pr.UserData)
	if err != nil {
		return err
	}
	data, err := cloudinit.ISO(map[string][]byte{"user-data": userData, "meta-data": cloudinit.MetaData(fmt.Sprintf("%s-%d", p.vmt.Name, vmid), p.vmt.Name)})
	if err != nil {
		return err
	}
	wait := func(upid string, err error) error {
		if err != nil {
			return err
		}
		return p.Proxmox.WaitTask(ctx, upid, shortTask)
	}
	if pr.DiskSize != nil {
		disk, size, err := bootDisk(cfg)
		if err != nil {
			return err
		}
		if size < pr.DiskSize.Value() {
			if err := wait(p.Proxmox.ResizeDisk(ctx, node, vmid, disk, fmt.Sprintf("%dM", mib(*pr.DiskSize)))); err != nil {
				return fmt.Errorf("growing the disk: %w", err)
			}
		}
	}
	if err := wait(p.Proxmox.UploadISO(ctx, node, pr.ISOStorage, prepareISO(t, p.vmt.Name), data)); err != nil {
		return fmt.Errorf("uploading the ISO: %w", err)
	}
	memory := int64(2048)
	if pr.Memory != nil {
		memory = mib(*pr.Memory)
	}
	return wait(p.Proxmox.UpdateVMConfig(ctx, node, vmid, url.Values{
		"cores": {strconv.Itoa(int(max(pr.Cores, 1)))}, "memory": {strconv.FormatInt(memory, 10)},
		"net0": {netDevice(pr.Network, false)}, "ide2": {iso + ",media=cdrom"},
	}))
}

// strip takes away what the VM had only to be prepared.
func (p *templatePass) strip(ctx context.Context, t *v1alpha1.BuiltTemplate, cfg proxmox.VMConfig) error {
	if cfg["ide2"] == "" && cfg["net0"] == "" {
		return nil
	}
	upid, err := p.Proxmox.UpdateVMConfig(ctx, t.Node, int(t.VMID), url.Values{"cores": {"1"}, "memory": {"1024"}, "delete": {"net0,ide2"}})
	if err == nil {
		err = p.Proxmox.WaitTask(ctx, upid, shortTask)
	}
	return err
}

// isoPatience is how long a template waits for its ISO to be deleted.
const isoPatience = 5 * time.Minute

// deleteISO deletes the ISO that a VM was prepared with. That comes before the VM is
// deleted: only its configuration says where the ISO is when the next pass has to try again.
func (p *templatePass) deleteISO(ctx context.Context, t *v1alpha1.BuiltTemplate, cfg proxmox.VMConfig) error {
	iso := volumeOf(cfg["ide2"])
	storage, _, ok := strings.Cut(iso, ":iso/"+prepareISO(t, p.vmt.Name))
	if !ok {
		if storage = descriptionValues(cfg["description"])[descISOStorage]; storage == "" {
			return nil
		}
		iso = storage + ":iso/" + prepareISO(t, p.vmt.Name)
	}
	upid, err := p.Proxmox.DeleteVolume(ctx, t.Node, storage, iso)
	if err == nil {
		err = p.Proxmox.WaitTask(ctx, upid, shortTask)
	}
	switch {
	case err == nil || proxmox.IsNotFound(err):
		return nil
	case proxmox.IsForbidden(err):
		ctrl.LoggerFrom(ctx).Info("couldn't delete a cloud-init ISO; delete it by hand", "volume", iso, "error", err.Error())
		return nil
	}
	return fmt.Errorf("deleting the ISO: %w", err)
}

// prepareError returns the end of what the VM says about its failure, if its agent may read files.
func (p *templatePass) prepareError(ctx context.Context, node string, vmid int) string {
	text, err := p.Proxmox.GuestFile(ctx, node, vmid, cloudinit.PrepareErrorFile)
	if err != nil {
		return "; its console in Proxmox shows why"
	}
	text = strings.Join(strings.Fields(strings.ToValidUTF8(text, "?")), " ")
	if r := []rune(text); len(r) > maxPrepareError {
		text = "…" + string(r[len(r)-maxPrepareError:])
	}
	return ": " + text
}
