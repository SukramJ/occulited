package system

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// vmRig is a system root with the given files and a fake command runner: systemctl show's answers
// for the manager and the guest agent's unit, qemu-ga's --version.
type vmRig struct {
	virt     string // the manager's Virtualization; "!" = systemctl fails
	unit     string // the unit's show output
	version  string
	verCalls int
}

func (g *vmRig) run(_ context.Context, name string, args ...string) ([]byte, error) {
	switch {
	case name == "systemctl" && len(args) == 2 && args[1] == "--property=Virtualization":
		if g.virt == "!" {
			return nil, errors.New("no systemd")
		}
		return []byte("Virtualization=" + g.virt + "\n"), nil
	case name == "systemctl" && len(args) == 3 && args[1] == guestAgentUnit:
		return []byte(g.unit), nil
	case strings.HasSuffix(name, "/usr/bin/qemu-ga") && len(args) == 1 && args[0] == "--version":
		g.verCalls++
		return []byte(g.version), nil
	}
	return nil, errors.New("unexpected command " + name + " " + strings.Join(args, " "))
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	unitRunning  = "LoadState=loaded\nActiveState=active\nSubState=running\n"
	unitSkipped  = "LoadState=loaded\nActiveState=inactive\nSubState=dead\n"
	unitFailed   = "LoadState=loaded\nActiveState=failed\nSubState=failed\n"
	unitNotFound = "LoadState=not-found\nActiveState=inactive\nSubState=dead\n"
	qgaVersion   = "QEMU Guest Agent 11.1.4\nCopyright (c) 2003-2026 Fabrice Bellard and the QEMU Project developers\n"
)

// occulited task 219: the section's view per system - bare metal and containers hidden, the
// hypervisor named, the guest agent's state on KVM/QEMU only.
func TestHypervisorView(t *testing.T) {
	qemuDMI := map[string]string{"sys/class/dmi/id/sys_vendor": "QEMU\n", "sys/class/dmi/id/product_name": "Standard PC (Q35 + ICH9, 2009)\n"}
	with := func(m map[string]string, more ...string) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			out[k] = v
		}
		for i := 0; i+1 < len(more); i += 2 {
			out[more[i]] = more[i+1]
		}
		return out
	}
	channel, bin := strings.TrimPrefix(GuestAgentPath, "/"), strings.TrimPrefix(guestAgentBin, "/")
	cases := []struct {
		name    string
		files   map[string]string
		rig     vmRig
		want    HypervisorView
		wantAgt *GuestAgentView
	}{
		{name: "bare metal", rig: vmRig{virt: "none"}, want: HypervisorView{Reason: "bare-metal"}},
		{name: "systemd says nothing", rig: vmRig{virt: ""}, want: HypervisorView{Reason: "bare-metal"}},
		{name: "systemd cannot be asked", rig: vmRig{virt: "!"}, want: HypervisorView{Reason: "unknown"}},
		{name: "container by systemd", rig: vmRig{virt: "lxc"}, want: HypervisorView{Reason: "container"}},
		{name: "container by the product", files: map[string]string{"run/systemd/container": "lxc\n"}, rig: vmRig{virt: "kvm"}, want: HypervisorView{Reason: "container"}},
		{name: "kvm, agent running", files: with(qemuDMI, channel, "", bin, "x"), rig: vmRig{virt: "kvm", unit: unitRunning, version: qgaVersion},
			want:    HypervisorView{Available: true, ID: "kvm", Name: "QEMU/KVM", Vendor: "QEMU", Product: "Standard PC (Q35 + ICH9, 2009)"},
			wantAgt: &GuestAgentView{State: "running", Channel: true, ActiveState: "active", SubState: "running", Version: "11.1.4"}},
		{name: "proxmox, no channel", files: with(qemuDMI, "sys/class/dmi/id/bios_vendor", "Proxmox distribution of EDK II\n", bin, "x"), rig: vmRig{virt: "kvm", unit: unitSkipped, version: qgaVersion},
			want:    HypervisorView{Available: true, ID: "kvm", Name: "Proxmox VE (KVM)", Vendor: "QEMU", Product: "Standard PC (Q35 + ICH9, 2009)"},
			wantAgt: &GuestAgentView{State: "no-channel", ActiveState: "inactive", SubState: "dead", Version: "11.1.4"}},
		{name: "kvm, channel, agent failed", files: with(nil, channel, "", bin, "x"), rig: vmRig{virt: "kvm", unit: unitFailed, version: qgaVersion},
			want:    HypervisorView{Available: true, ID: "kvm", Name: "KVM"},
			wantAgt: &GuestAgentView{State: "not-running", Channel: true, ActiveState: "failed", SubState: "failed", Version: "11.1.4"}},
		{name: "qemu without kvm, no qemu-ga", files: with(nil, channel, ""), rig: vmRig{virt: "qemu", unit: unitNotFound},
			want:    HypervisorView{Available: true, ID: "qemu", Name: "QEMU"},
			wantAgt: &GuestAgentView{State: "not-installed", Channel: true, ActiveState: "inactive", SubState: "dead"}},
		{name: "binary there, unit not found", files: with(nil, channel, "", bin, "x"), rig: vmRig{virt: "kvm", unit: unitNotFound, version: qgaVersion},
			want:    HypervisorView{Available: true, ID: "kvm", Name: "KVM"},
			wantAgt: &GuestAgentView{State: "not-installed", Channel: true, ActiveState: "inactive", SubState: "dead", Version: "11.1.4"}},
		{name: "hyper-v: no agent line", files: map[string]string{"sys/class/dmi/id/sys_vendor": "Microsoft Corporation\n", "sys/class/dmi/id/product_name": "Virtual Machine\n"}, rig: vmRig{virt: "microsoft"},
			want: HypervisorView{Available: true, ID: "microsoft", Name: "Microsoft Hyper-V", Vendor: "Microsoft Corporation", Product: "Virtual Machine"}},
		{name: "an identifier systemd added later", rig: vmRig{virt: "newvm"}, want: HypervisorView{Available: true, ID: "newvm", Name: "newvm"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeTree(t, root, c.files)
			rig := c.rig
			h := &Hypervisor{Root: Root(root), Run: rig.run}
			got := h.View(context.Background())
			agt := got.Agent
			got.Agent = nil
			if got != c.want {
				t.Errorf("view %+v, want %+v", got, c.want)
			}
			switch {
			case c.wantAgt == nil && agt != nil:
				t.Errorf("agent %+v, want none", *agt)
			case c.wantAgt != nil && (agt == nil || *agt != *c.wantAgt):
				t.Errorf("agent %+v, want %+v", agt, *c.wantAgt)
			}
		})
	}
}

// The virtualization is asked once; a failed ask is asked again. qemu-ga's version is read once
// per binary and again when the binary changes (a system update).
func TestHypervisorCaches(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, guestAgentBin)
	writeTree(t, root, map[string]string{strings.TrimPrefix(guestAgentBin, "/"): "x", strings.TrimPrefix(GuestAgentPath, "/"): ""})
	asks := 0
	rig := &vmRig{virt: "!", unit: unitRunning, version: qgaVersion}
	h := &Hypervisor{Root: Root(root), Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if len(args) == 2 && args[1] == "--property=Virtualization" {
			asks++
		}
		return rig.run(ctx, name, args...)
	}}
	if v := h.View(context.Background()); v.Reason != "unknown" {
		t.Fatalf("first view %+v", v)
	}
	rig.virt = "kvm"
	for range 3 {
		if v := h.View(context.Background()); v.Agent == nil || v.Agent.Version != "11.1.4" {
			t.Fatalf("view %+v", v)
		}
	}
	if asks != 2 || rig.verCalls != 1 {
		t.Errorf("asked systemd %d times, qemu-ga %d times; want 2 and 1", asks, rig.verCalls)
	}
	rig.virt = "none" // never asked again
	rig.version = "QEMU Guest Agent 11.2.0\n"
	if err := os.WriteFile(bin, []byte("xy"), 0o755); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(bin, later, later); err != nil {
		t.Fatal(err)
	}
	if v := h.View(context.Background()); v.Agent == nil || v.Agent.Version != "11.2.0" || rig.verCalls != 2 {
		t.Errorf("after the update: %+v, %d calls", v.Agent, rig.verCalls)
	}
}

func TestGuestAgentVersion(t *testing.T) {
	for in, want := range map[string]string{
		qgaVersion: "11.1.4",
		"QEMU Guest Agent 9.2.0 (Debian 1:9.2+dfsg-1)": "9.2.0",
		"":                           "",
		"qemu-ga: unknown option\n":  "",
		"  QEMU Guest Agent 8.0.0\n": "8.0.0",
	} {
		if got := guestAgentVersion(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A real exec when no runner is set: a command that is not there is an error, not a panic, and
// the view says unknown.
func TestHypervisorExec(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	h := &Hypervisor{Root: Root(t.TempDir())}
	if v := h.View(context.Background()); v.Reason != "unknown" {
		t.Errorf("view %+v", v)
	}
}
