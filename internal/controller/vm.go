package controller

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/api/resource"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Helpers about the VMs the operator creates: names, ownership, tags and the parts
// of a Proxmox configuration it reads.

// managedTag is the Proxmox tag on every VM the operator creates.
const managedTag = "pvekit"

// isoPrefix starts the file name of every cloud-init ISO the operator uploads.
const isoPrefix = "pvekit-"

// Description keys that record which cluster and VMNodePool own a VM.
const (
	descCluster  = "pvekit.dev/cluster"
	descNodePool = "pvekit.dev/vmnodepool"
	// descNamePattern is the name a VM gets at its first boot, with {ip} for its address.
	descNamePattern = "pvekit.dev/name-pattern"
)

// suffixChars are the characters of VM name suffixes: no vowels, so no words.
const suffixChars = "bcdfghjklmnpqrstvwxz2456789"

// maxNameLength is how long a hostname, and so a VM's name, can be.
const maxNameLength = 63

// namePlaceholders are what spec.vmNameTemplate can contain, besides {random} and {ip}.
var namePlaceholders = map[string]func(np *v1alpha1.VMNodePool, node string, vmid int, size vmSize) string{
	"{pool}": func(np *v1alpha1.VMNodePool, _ string, _ int, _ vmSize) string { return np.Name },
	"{config}": func(np *v1alpha1.VMNodePool, _ string, _ int, _ vmSize) string {
		return np.Spec.CloudInitConfigRef.Name
	},
	"{cpu}": func(_ *v1alpha1.VMNodePool, _ string, _ int, size vmSize) string {
		return strconv.Itoa(int(size.cores))
	},
	"{memory}": func(_ *v1alpha1.VMNodePool, _ string, _ int, size vmSize) string {
		return strconv.FormatInt(size.mib, 10)
	},
	"{proxmoxNode}": func(_ *v1alpha1.VMNodePool, node string, _ int, _ vmSize) string { return node },
	"{vmid}":        func(_ *v1alpha1.VMNodePool, _ string, vmid int, _ vmSize) string { return strconv.Itoa(vmid) },
}

const (
	randomPlaceholder = "{random}"
	ipPlaceholder     = "{ip}"
	maxIPLength       = 39 // of an IPv6 address
)

// nameTemplate returns the template of a pool's generated names.
func nameTemplate(np *v1alpha1.VMNodePool) string {
	return cmp.Or(np.Spec.VMNameTemplate, cmp.Or(np.Spec.VMNamePrefix, np.Name)+"-"+randomPlaceholder)
}

// generateName fills in a pool's template for a VM. A template with {ip} also gives a pattern: the
// name that the VM gets once it has an address. Until then, vm and its VMID stand for that.
func generateName(np *v1alpha1.VMNodePool, node string, vmid int, size vmSize) (name, pattern string, err error) {
	name = nameTemplate(np)
	for placeholder, value := range namePlaceholders {
		if strings.Contains(name, placeholder) {
			name = strings.ReplaceAll(name, placeholder, hostnamePart(value(np, node, vmid, size)))
		}
	}
	name = strings.ReplaceAll(name, randomPlaceholder, randomSuffix())
	if strings.Contains(name, ipPlaceholder) {
		pattern = name
		if n := len(withIP(pattern, strings.Repeat("0", maxIPLength))); n > maxNameLength {
			return "", "", fmt.Errorf("vmNameTemplate makes the name %s, which can have %d characters with an IPv6 address; at most %d are allowed", name, n, maxNameLength)
		}
		name = withIP(pattern, "vm"+strconv.Itoa(vmid))
	}
	if len(name) > maxNameLength {
		return "", "", fmt.Errorf("vmNameTemplate makes the name %s, which has %d characters; at most %d are allowed", name, len(name), maxNameLength)
	}
	return name, pattern, nil
}

// withIP fills in the address in the pattern of a name.
func withIP(pattern, ip string) string {
	return strings.ReplaceAll(pattern, ipPlaceholder, hostnamePart(ip))
}

// initialName is the name a VM was created with.
func initialName(e v1alpha1.VMStatus) string { return cmp.Or(e.InitialName, e.Name) }

// nameFromISO returns the name a VM was created with from its CD drive, or "".
func nameFromISO(drive string) string {
	_, file, _ := strings.Cut(volumeOf(drive), ":iso/"+isoPrefix)
	name, ok := strings.CutSuffix(file, ".iso")
	if !ok {
		return ""
	}
	return name
}

// hostnamePart makes a value fit for a hostname: lower case, with - for everything that isn't a
// letter or a digit.
func hostnamePart(s string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(s)), "-")
}

// randomSuffix returns five random characters.
func randomSuffix() string {
	b := make([]byte, 5)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(suffixChars))))
		if err != nil {
			panic(err)
		}
		b[i] = suffixChars[n.Int64()]
	}
	return string(b)
}

// description is the Proxmox description of a VM the operator creates. The lines with the
// cluster and the node pool are how the operator recognises its VMs. The ones of origin,
// see originKeys, say what the VM was built from.
func description(clusterID, nodePool string, origin map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Managed by proxmox-operator. Don't edit or delete this VM by hand: change or delete the VMNodePool.\n\n%s: %s\n%s: %s\n",
		descCluster, clusterID, descNodePool, nodePool)
	for _, key := range append(slices.Clone(originKeys), descHashKey) {
		if v := origin[key]; v != "" {
			fmt.Fprintf(&b, "%s: %s\n", key, v)
		}
	}
	return b.String()
}

// descriptionValues returns the "key: value" lines of a VM's description.
func descriptionValues(desc string) map[string]string {
	values := map[string]string{}
	for line := range strings.SplitSeq(desc, "\n") {
		if key, value, ok := strings.Cut(line, ":"); ok {
			values[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return values
}

// ownedBy reports whether a VM's description says this cluster's node pool owns it.
func ownedBy(desc, clusterID, nodePool string) bool {
	values := descriptionValues(desc)
	return values[descCluster] == clusterID && values[descNodePool] == nodePool
}

// isoFile is the file name of a VM's cloud-init ISO.
func isoFile(vm string) string { return isoPrefix + vm + ".iso" }

// isoVolume is the volume ID of a VM's cloud-init ISO on a storage.
func isoVolume(storage, vm string) string { return storage + ":iso/" + isoFile(vm) }

// managed reports whether a VM carries the operator's tag, which it sets with the
// rest of the VM's configuration.
func managed(cfg proxmox.VMConfig) bool {
	return slices.Contains(tagsOf(cfg["tags"]), managedTag)
}

// vmTags returns the tags of a node pool's new VMs, each once.
func vmTags(nodePool *v1alpha1.VMNodePool, cic *v1alpha1.CloudInitConfig) []string {
	var tags []string
	for _, t := range slices.Concat([]string{managedTag, nodePool.Name}, cic.Spec.Tags, nodePool.Spec.VM.Tags) {
		if !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	return tags
}

// tagsOf splits Proxmox's list of tags.
func tagsOf(tags string) []string {
	return strings.FieldsFunc(tags, func(r rune) bool { return r == ';' || r == ',' || r == ' ' })
}

// belongsToOther reports whether a VM's tags say that it belongs to one of the other node
// pools, so that it needn't be read. Its description has the last word, so a VM without a
// clear answer isn't skipped.
func belongsToOther(tags, nodePool string, others map[string]bool) bool {
	list := tagsOf(tags)
	return slices.Contains(list, managedTag) && !slices.Contains(list, nodePool) &&
		slices.ContainsFunc(list, func(t string) bool { return others[t] })
}

// parallelReads is how many requests one pass makes to Proxmox at the same time. Proxmox
// answers with a few processes, which others need too.
const parallelReads = 5

// inParallel calls f for 0 to n-1, parallelReads at a time, and waits for all.
func inParallel(n int, f func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallelReads)
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i)
		})
	}
	wg.Wait()
}

// cloudInitDrives returns the config keys of Proxmox cloud-init drives, which the
// operator's ISO replaces.
func cloudInitDrives(cfg proxmox.VMConfig) []string {
	var keys []string
	for k, v := range cfg {
		if isDiskKey(k) && strings.Contains(strings.SplitN(v, ",", 2)[0], "cloudinit") {
			keys = append(keys, k)
		}
	}
	return keys
}

// isDiskKey reports whether a config key is a disk or CD-ROM slot (scsi0, ide2...).
func isDiskKey(k string) bool {
	for _, bus := range []string{"scsi", "virtio", "sata", "ide"} {
		if n, ok := strings.CutPrefix(k, bus); ok {
			_, err := strconv.Atoi(n)
			return err == nil
		}
	}
	return false
}

// ownDisks returns the volumes of a VM's own disks by storage, without CD-ROMs that are
// ISO images and disks of other VMs.
func ownDisks(cfg proxmox.VMConfig, vmid int) map[string][]string {
	disks := map[string][]string{}
	for k, v := range cfg {
		if !isDiskKey(k) && k != "efidisk0" && k != "tpmstate0" {
			continue
		}
		volume := volumeOf(v)
		storage, name, ok := strings.Cut(volume, ":")
		if ok && strings.Contains(name, fmt.Sprintf("vm-%d-", vmid)) {
			disks[storage] = append(disks[storage], volume)
		}
	}
	return disks
}

// bootDisk returns the key and size in bytes of a VM's boot disk.
func bootDisk(cfg proxmox.VMConfig) (string, int64, error) {
	var candidates []string
	if order, ok := strings.CutPrefix(cfg["boot"], "order="); ok {
		candidates = strings.Split(order, ";")
	}
	if cfg["bootdisk"] != "" {
		candidates = append(candidates, cfg["bootdisk"])
	}
	for _, k := range candidates {
		v, ok := cfg[k]
		if !ok || !isDiskKey(k) || strings.Contains(v, "media=cdrom") {
			continue
		}
		size, err := diskSize(v)
		return k, size, err
	}
	return "", 0, fmt.Errorf("can't find the boot disk in boot=%q bootdisk=%q", cfg["boot"], cfg["bootdisk"])
}

// diskSize returns the size= option of a disk, in bytes.
func diskSize(disk string) (int64, error) {
	for _, opt := range strings.Split(disk, ",") {
		if v, ok := strings.CutPrefix(opt, "size="); ok {
			v = strings.TrimSuffix(v, "B")
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				return n, nil // plain bytes
			}
			// Proxmox units are binary: 64G is 64Gi.
			q, err := resource.ParseQuantity(v + "i")
			if err != nil {
				return 0, fmt.Errorf("disk size %q: %w", v, err)
			}
			return q.Value(), nil
		}
	}
	return 0, fmt.Errorf("disk %q has no size", disk)
}

// macOf returns the MAC address of a network device option such as
// "virtio=BC:24:11:2C:0E:D1,bridge=vmbr0", or "".
func macOf(nic string) string {
	opts := strings.Split(nic, ",")
	for _, opt := range opts {
		if mac, ok := strings.CutPrefix(opt, "macaddr="); ok {
			return mac
		}
	}
	// The short form puts the MAC address after the model: virtio=BC:24:11:...
	if model, mac, ok := strings.Cut(opts[0], "="); ok && model != "model" {
		return mac
	}
	return ""
}

// volumeOf returns the volume of a disk or CD-ROM option, the part before the first
// comma.
func volumeOf(drive string) string { return strings.SplitN(drive, ",", 2)[0] }

// mib returns q in whole MiB.
func mib(q resource.Quantity) int64 { return q.Value() >> 20 }
