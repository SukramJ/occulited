package system

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hobbyquaker/occulited/internal/unitshow"
)

// Hypervisor is the Hardware page's virtual machine section (occulited task 219): on a virtual
// machine the hypervisor, and on KVM/QEMU the QEMU guest agent's state - running, not running, or
// the VM has no guest agent channel, in which case the unit's ConditionPathExists skipped it and the
// page says how to switch the channel on. Nothing here needs root: systemd's own detection is the
// manager's Virtualization property, the DMI strings are world-readable, the unit's state is
// `systemctl show` and the version `qemu-ga --version`. Bare metal and containers answer
// available false and the page hides the section.
type Hypervisor struct {
	Root Root
	// Run runs a command and returns its standard output; nil = exec.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)

	mu       sync.Mutex
	detected bool
	virt     string // systemd's identifier, "" = none
	dmi      dmiStrings
	agentVer string // qemu-ga's version, read once per binary
	agentKey string // the binary's size and mtime the version was read from
}

type dmiStrings struct{ sysVendor, product, biosVendor, biosVersion, boardVendor string }

// GuestAgentPath is the virtio port qemu-ga talks over; the unit needs it (ConditionPathExists).
const GuestAgentPath = "/dev/virtio-ports/org.qemu.guest_agent.0"

// guestAgentBin is the agent as the fork installs it (x86_64-ova, generic-aarch64).
const guestAgentBin = "/usr/bin/qemu-ga"

// guestAgentUnit is the fork's unit (overlay/lite/usr/lib/systemd/system).
const guestAgentUnit = "qemu-guest-agent.service"

// HypervisorView is GET /hardware/hypervisor.
type HypervisorView struct {
	// Available: a virtual machine; the page shows the section only then. Reason says why not:
	// bare-metal, container, unknown (systemd could not be asked).
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// ID is systemd's identifier (systemd-detect-virt): kvm, qemu, microsoft, vmware, oracle, xen, ...
	ID string `json:"id,omitempty"`
	// Name is a readable name: "Proxmox VE (KVM)", "Microsoft Hyper-V", the identifier where none is known.
	Name string `json:"name,omitempty"`
	// Vendor and Product are the DMI's system vendor and product name, where the firmware sets them.
	Vendor  string `json:"vendor,omitempty"`
	Product string `json:"product,omitempty"`
	// Agent is the QEMU guest agent on KVM and QEMU; absent on other hypervisors.
	Agent *GuestAgentView `json:"agent,omitempty"`
}

// GuestAgentView is the QEMU guest agent's state.
type GuestAgentView struct {
	// State: running; not-running (the channel is there, the unit is not active: ActiveState and
	// SubState say how); no-channel (the VM has no guest agent channel: the hypervisor's option is
	// off, the unit was skipped); not-installed (the image has no qemu-ga).
	State string `json:"state"`
	// Channel: the virtio port exists.
	Channel     bool   `json:"channel"`
	ActiveState string `json:"active_state,omitempty"`
	SubState    string `json:"sub_state,omitempty"`
	// Version is qemu-ga's version ("11.1.4"), "" when it could not be read.
	Version string `json:"version,omitempty"`
}

// vmNames are systemd-detect-virt's virtual machine identifiers and a readable name; a container
// identifier is not among them.
var vmNames = map[string]string{
	"kvm": "KVM", "qemu": "QEMU", "amazon": "Amazon EC2", "zvm": "IBM z/VM", "vmware": "VMware",
	"microsoft": "Microsoft Hyper-V", "oracle": "Oracle VirtualBox", "powervm": "IBM PowerVM",
	"xen": "Xen", "bochs": "Bochs", "uml": "User-mode Linux", "parallels": "Parallels", "bhyve": "bhyve",
	"qnx": "QNX hypervisor", "acrn": "ACRN", "apple": "Apple Virtualization", "sre": "LMHS SRE",
	"google": "Google Compute Engine",
}

// containerIDs are systemd-detect-virt's container identifiers.
var containerIDs = map[string]bool{
	"openvz": true, "lxc": true, "lxc-libvirt": true, "systemd-nspawn": true, "docker": true,
	"podman": true, "rkt": true, "wsl": true, "proot": true, "pouch": true, "container-other": true,
}

func (h *Hypervisor) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if h.Run != nil {
		return h.Run(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).Output()
}

func (h *Hypervisor) dmiRead(name string) string {
	b, err := os.ReadFile(h.Root.join("/sys/class/dmi/id/" + name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// detect asks systemd once: the virtualization does not change while the system runs. A failed
// ask is tried again at the next view.
func (h *Hypervisor) detect(ctx context.Context) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.detected {
		return h.virt, true
	}
	out, err := h.run(ctx, "systemctl", "show", "--property=Virtualization")
	if err != nil {
		return "", false
	}
	h.virt = ""
	for _, b := range unitshow.Blocks(out) {
		if v, ok := b["Virtualization"]; ok {
			h.virt = strings.ToLower(v)
		}
	}
	h.dmi = dmiStrings{sysVendor: h.dmiRead("sys_vendor"), product: h.dmiRead("product_name"),
		biosVendor: h.dmiRead("bios_vendor"), biosVersion: h.dmiRead("bios_version"), boardVendor: h.dmiRead("board_vendor")}
	h.detected = true
	return h.virt, true
}

// readableName names the hypervisor: the identifier's name, refined by the DMI strings where they
// say more (Proxmox VE's OVMF names itself; QEMU's machine names itself as the system vendor).
func readableName(id string, d dmiStrings) string {
	name := vmNames[id]
	if name == "" {
		name = id
	}
	all := strings.ToLower(strings.Join([]string{d.sysVendor, d.product, d.biosVendor, d.biosVersion, d.boardVendor}, " "))
	switch {
	case strings.Contains(all, "proxmox"):
		return "Proxmox VE (" + name + ")"
	case id == "kvm" && strings.EqualFold(d.sysVendor, "QEMU"):
		return "QEMU/KVM"
	}
	return name
}

// View is the section's state; ctx bounds the commands.
func (h *Hypervisor) View(ctx context.Context) HypervisorView {
	if h.Root.Container() != "" {
		return HypervisorView{Reason: "container"}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, ok := h.detect(ctx)
	switch {
	case !ok:
		return HypervisorView{Reason: "unknown"}
	case id == "" || id == "none":
		return HypervisorView{Reason: "bare-metal"}
	case containerIDs[id]:
		return HypervisorView{Reason: "container"}
	}
	h.mu.Lock()
	d := h.dmi
	h.mu.Unlock()
	v := HypervisorView{Available: true, ID: id, Name: readableName(id, d), Vendor: d.sysVendor, Product: d.product}
	if id == "kvm" || id == "qemu" {
		v.Agent = h.agent(ctx)
	}
	return v
}

func (h *Hypervisor) agent(ctx context.Context) *GuestAgentView {
	a := &GuestAgentView{}
	_, err := os.Stat(h.Root.join(GuestAgentPath))
	a.Channel = err == nil
	fi, berr := os.Stat(h.Root.join(guestAgentBin))
	if berr == nil {
		a.Version = h.version(ctx, fi)
	}
	if out, err := h.run(ctx, "systemctl", "show", guestAgentUnit, "--property=LoadState,ActiveState,SubState"); err == nil {
		if bs := unitshow.Blocks(out); len(bs) > 0 {
			a.ActiveState, a.SubState = bs[0]["ActiveState"], bs[0]["SubState"]
			if bs[0]["LoadState"] == "not-found" {
				berr = os.ErrNotExist
			}
		}
	}
	switch {
	case berr != nil:
		a.State = "not-installed"
	case !a.Channel:
		a.State = "no-channel"
	case a.ActiveState == "active":
		a.State = "running"
	default:
		a.State = "not-running"
	}
	return a
}

// version runs `qemu-ga --version` once per binary ("QEMU Guest Agent 11.1.4" and a copyright
// line); an update of the system is a new binary and is read again.
func (h *Hypervisor) version(ctx context.Context, fi os.FileInfo) string {
	key := strconv.FormatInt(fi.ModTime().UnixNano(), 10) + "/" + strconv.FormatInt(fi.Size(), 10)
	h.mu.Lock()
	if h.agentKey == key {
		v := h.agentVer
		h.mu.Unlock()
		return v
	}
	h.mu.Unlock()
	out, err := h.run(ctx, h.Root.join(guestAgentBin), "--version")
	if err != nil {
		return ""
	}
	v := guestAgentVersion(string(out))
	h.mu.Lock()
	h.agentKey, h.agentVer = key, v
	h.mu.Unlock()
	return v
}

// guestAgentVersion reads the version from qemu-ga's first line: the first word that starts with a
// digit ("QEMU Guest Agent 11.1.4" -> 11.1.4; a distribution suffix such as "(Debian 1:9.2+dfsg-1)"
// is not taken).
func guestAgentVersion(out string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	for _, w := range strings.Fields(first) {
		if w != "" && w[0] >= '0' && w[0] <= '9' {
			return w
		}
	}
	return ""
}
