package bmc

import (
	"context"
	"fmt"
	"strings"

	"github.com/stmcginnis/gofish/schemas"
)

// BootTarget is the neutral one-shot/persistent boot device selector used by
// the inspection/provisioning flow. It maps onto Redfish
// BootSourceOverrideTarget values in setBoot.
type BootTarget string

const (
	// BootCD boots the virtual/optical media (the inspection ramdisk ISO).
	BootCD BootTarget = "cd"
	// BootPXE boots the primary NIC via PXE (the iPXE fallback path).
	BootPXE BootTarget = "pxe"
	// BootDisk boots the local hard drive (post-provision, normal operation).
	BootDisk BootTarget = "disk"
)

// findSystem resolves a ComputerSystem by its Redfish Id or, failing that, by
// its SMBIOS UUID. A real BMC exposes one System; the sushy lab (and Redfish
// aggregators) expose many behind one service root, so every action must name
// which System it targets (docs/02-architecture.md §5).
func (c *Connection) findSystem(ctx context.Context, systemID string) (*schemas.ComputerSystem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	systems, err := c.api.Service.Systems()
	if err != nil {
		return nil, fmt.Errorf("list systems: %w", err)
	}
	for _, s := range systems {
		if s.ID == systemID || (s.UUID != "" && strings.EqualFold(s.UUID, systemID)) {
			return s, nil
		}
	}
	return nil, fmt.Errorf("system %q not found behind endpoint", systemID)
}

// PowerState returns the Redfish PowerState (On/Off/...) of one System.
func (c *Connection) PowerState(ctx context.Context, systemID string) (string, error) {
	sys, err := c.findSystem(ctx, systemID)
	if err != nil {
		return "", err
	}
	return string(sys.PowerState), nil
}

// PowerOn turns a System on. No-op-safe: Redfish returns an error if already
// on, which callers that just want "make sure it's running" can ignore.
func (c *Connection) PowerOn(ctx context.Context, systemID string) error {
	return c.reset(ctx, systemID, schemas.OnResetType)
}

// PowerOff forces a System off (ForceOff, not GracefulShutdown — the ramdisk
// has already done its work or we are recovering a wedged host).
func (c *Connection) PowerOff(ctx context.Context, systemID string) error {
	return c.reset(ctx, systemID, schemas.ForceOffResetType)
}

// PowerCycle power-cycles a System. If the System is currently Off it is
// simply powered On (a PowerCycle/ForceRestart on an off host is rejected by
// many BMCs). This is the "boot it into the ramdisk regardless of current
// state" primitive the inspect trigger needs.
//
// Vendor divergence: sushy honors PowerCycle when On; some Dell iDRAC / HPE
// iLO firmware only accept ForceRestart, so we fall back to that. Real
// hardware quirks belong in the quirks-as-data layer (docs/02 §5) once
// measured; recorded here as the known behavior for the emulator.
func (c *Connection) PowerCycle(ctx context.Context, systemID string) error {
	sys, err := c.findSystem(ctx, systemID)
	if err != nil {
		return err
	}
	if sys.PowerState == schemas.OffPowerState {
		_, err := sys.Reset(schemas.OnResetType)
		return err
	}
	if _, err := sys.Reset(schemas.PowerCycleResetType); err != nil {
		// Fallback for BMCs that reject PowerCycle but accept ForceRestart.
		_, ferr := sys.Reset(schemas.ForceRestartResetType)
		return ferr
	}
	return nil
}

func (c *Connection) reset(ctx context.Context, systemID string, rt schemas.ResetType) error {
	sys, err := c.findSystem(ctx, systemID)
	if err != nil {
		return err
	}
	_, err = sys.Reset(rt)
	return err
}

// SetBootOverride sets the next-boot device for a System. When once is true
// the override is one-shot (Redfish resets it to Disabled after the next boot,
// per spec); otherwise it is Continuous.
//
// BootSourceOverrideMode is deliberately NOT sent. Prospect targets UEFI
// machines whose mode already is UEFI, and PATCHing Mode is destructive on
// sushy-tools' libvirt backend: set_boot_mode deletes the domain's
// <loader>/<nvram> elements and rebuilds them with emulator defaults, wiping
// the lab's explicit OVMF pflash config (sushy-tools 2.2.0,
// libvirtdriver._build_os_element_fw_manualselection). Real-vendor
// divergence: some BMCs (older Supermicro, certain iLO fw) also mishandle
// Mode or silently reset overrides — per-model behavior belongs in the
// quirks-as-data layer (docs/02 §5) once measured on hardware.
func (c *Connection) SetBootOverride(ctx context.Context, systemID string, target BootTarget, once bool) error {
	sys, err := c.findSystem(ctx, systemID)
	if err != nil {
		return err
	}

	var rfTarget schemas.BootSource
	switch target {
	case BootCD:
		rfTarget = schemas.CdBootSource
	case BootPXE:
		rfTarget = schemas.PxeBootSource
	case BootDisk:
		rfTarget = schemas.HddBootSource
	default:
		return fmt.Errorf("unknown boot target %q (want cd|pxe|disk)", target)
	}

	enabled := schemas.ContinuousBootSourceOverrideEnabled
	if once {
		enabled = schemas.OnceBootSourceOverrideEnabled
	}

	return sys.SetBoot(&schemas.Boot{
		BootSourceOverrideTarget:  rfTarget,
		BootSourceOverrideEnabled: enabled,
	})
}

// cdMedia locates the CD/DVD VirtualMedia slot for a System. Redfish moved
// VirtualMedia from the Manager onto the ComputerSystem in schema 1.5+; real
// BMCs are split across both, so we try the System first (newer sushy, modern
// iDRAC/iLO) and fall back to walking the managing Managers (older firmware,
// and the path hack/e2e/smoke.sh exercises).
func (c *Connection) cdMedia(systemID string) (*schemas.VirtualMedia, error) {
	sys, err := c.findSystemNoCtx(systemID)
	if err != nil {
		return nil, err
	}

	if media, merr := sys.VirtualMedia(); merr == nil {
		if cd := pickCD(media); cd != nil {
			return cd, nil
		}
	}

	mgrs, merr := sys.ManagedBy()
	if merr != nil {
		return nil, fmt.Errorf("system %s: no VirtualMedia on system and manager walk failed: %w", systemID, merr)
	}
	for _, m := range mgrs {
		media, verr := m.VirtualMedia()
		if verr != nil {
			continue
		}
		if cd := pickCD(media); cd != nil {
			return cd, nil
		}
	}
	return nil, fmt.Errorf("system %s: no CD/DVD virtual media slot found", systemID)
}

// pickCD returns the first CD/DVD-capable virtual media, falling back to a
// slot whose Id/Name looks like a CD when MediaTypes is unpopulated (some
// emulators and BMCs leave it empty).
func pickCD(media []*schemas.VirtualMedia) *schemas.VirtualMedia {
	for _, vm := range media {
		for _, t := range vm.MediaTypes {
			if t == schemas.CDVirtualMediaType || t == schemas.DVDVirtualMediaType {
				return vm
			}
		}
	}
	for _, vm := range media {
		if len(vm.MediaTypes) == 0 && looksLikeCD(vm.ID, vm.Name) {
			return vm
		}
	}
	return nil
}

func looksLikeCD(id, name string) bool {
	for _, s := range []string{id, name} {
		l := strings.ToLower(s)
		if strings.Contains(l, "cd") || strings.Contains(l, "dvd") {
			return true
		}
	}
	return false
}

// InsertVirtualMedia inserts an ISO (by URL, fetched by the BMC/emulator) into
// the System's CD virtual media slot, write-protected. isoURL must be
// reachable by the BMC, not by Prospect — on the sushy lab that is a URL
// libvirt/qemu can pull (see hack/e2e/inspect-e2e.sh).
func (c *Connection) InsertVirtualMedia(ctx context.Context, systemID, isoURL string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cd, err := c.cdMedia(systemID)
	if err != nil {
		return err
	}
	if cd.Inserted != nil && *cd.Inserted {
		// Idempotency: eject a stale image first so a re-run isn't rejected.
		_, _ = cd.EjectMedia()
	}
	insertTrue := true
	if _, err := cd.InsertMedia(&schemas.VirtualMediaInsertMediaParameters{
		Image:          isoURL,
		Inserted:       &insertTrue,
		WriteProtected: &insertTrue,
	}); err != nil {
		return fmt.Errorf("insert virtual media %q: %w", isoURL, err)
	}
	return nil
}

// EjectVirtualMedia ejects any media from the System's CD virtual media slot.
// Safe to call when nothing is inserted.
func (c *Connection) EjectVirtualMedia(ctx context.Context, systemID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cd, err := c.cdMedia(systemID)
	if err != nil {
		return err
	}
	if cd.Inserted == nil || !*cd.Inserted {
		return nil
	}
	if _, err := cd.EjectMedia(); err != nil {
		return fmt.Errorf("eject virtual media: %w", err)
	}
	return nil
}

// findSystemNoCtx is the ctx-free variant used by the VirtualMedia helpers,
// which are already reached through a ctx-checked public method.
func (c *Connection) findSystemNoCtx(systemID string) (*schemas.ComputerSystem, error) {
	return c.findSystem(context.Background(), systemID)
}

// BootStatus is a point-in-time read of the pieces the action engine's
// boot-from-disk verification cares about (docs/02-architecture.md §4 step
// 3): power state, the current boot override target, and whether the CD
// virtual media slot still holds an image.
type BootStatus struct {
	// PowerState is the Redfish PowerState string ("On", "Off", ...).
	PowerState string
	// OverrideTarget is the Redfish BootSourceOverrideTarget ("Hdd", "Cd",
	// "None", ...).
	OverrideTarget string
	// MediaInserted reports whether the CD virtual media slot has an image
	// inserted. False when no CD slot exists at all.
	MediaInserted bool
}

// ReadBootStatus reads the System's power state, boot override target, and
// CD virtual-media insertion state in one call.
func (c *Connection) ReadBootStatus(ctx context.Context, systemID string) (BootStatus, error) {
	sys, err := c.findSystem(ctx, systemID)
	if err != nil {
		return BootStatus{}, err
	}
	st := BootStatus{
		PowerState:     string(sys.PowerState),
		OverrideTarget: string(sys.Boot.BootSourceOverrideTarget),
	}
	// Media state is best-effort: a system with no CD slot is simply
	// "nothing inserted".
	if cd, cerr := c.cdMedia(systemID); cerr == nil && cd.Inserted != nil {
		st.MediaInserted = *cd.Inserted
	}
	return st, nil
}
