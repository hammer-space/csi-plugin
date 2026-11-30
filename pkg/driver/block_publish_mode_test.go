package driver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/hammer-space/csi-plugin/pkg/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeBlockHost stands in for the loop-device and device-node operations of
// the raw block publish path.
type fakeBlockHost struct {
	attaches []struct {
		device   string
		attached bool
	}
	readOnly  map[string]bool   // device or target -> kernel access mode
	numbers   map[string]uint64 // device node or publish target -> device number
	cleanedUp []string
	bindErr   error
	bound     []string
}

func useFakeBlockHost(t *testing.T, h *fakeBlockHost) {
	t.Helper()
	origAttach, origAttachNew, origCleanup, origRO, origNumber := attachLoopDevice, attachNewLoopDevice, cleanupLoopDevice, blockDeviceReadOnly, blockDeviceNumber
	origBind, origEnsure, origRelease, origMountPoint := bindMountDevice, ensureBackingShare, releaseBackingShare, isMountPoint
	t.Cleanup(func() {
		attachLoopDevice, attachNewLoopDevice, cleanupLoopDevice, blockDeviceReadOnly, blockDeviceNumber = origAttach, origAttachNew, origCleanup, origRO, origNumber
		bindMountDevice, ensureBackingShare, releaseBackingShare, isMountPoint = origBind, origEnsure, origRelease, origMountPoint
	})
	attachLoopDevice = func(string, bool) (string, bool, error) {
		if len(h.attaches) == 0 {
			t.Fatal("unexpected loop attach")
		}
		next := h.attaches[0]
		h.attaches = h.attaches[1:]
		return next.device, next.attached, nil
	}
	attachNewLoopDevice = func(file string, readOnly bool) (string, error) {
		device, attached, err := attachLoopDevice(file, readOnly)
		if !attached {
			t.Fatal("replacement attach must create a new device")
		}
		return device, err
	}
	cleanupLoopDevice = func(_ context.Context, dev string) { h.cleanedUp = append(h.cleanedUp, dev) }
	blockDeviceReadOnly = func(path string) (bool, error) {
		ro, ok := h.readOnly[path]
		if !ok {
			return false, errors.New("no such device")
		}
		return ro, nil
	}
	blockDeviceNumber = func(path string) (uint64, error) {
		n, ok := h.numbers[path]
		if !ok {
			return 0, errors.New("not a block device")
		}
		return n, nil
	}
	bindMountDevice = func(source, target string) error {
		h.bound = append(h.bound, source)
		return h.bindErr
	}
	ensureBackingShare = func(*CSIDriver, context.Context, string, *common.HSVolume) error { return nil }
	releaseBackingShare = func(*CSIDriver, context.Context, string) (bool, error) { return false, nil }
}

func attach(device string, attached bool) struct {
	device   string
	attached bool
} {
	return struct {
		device   string
		attached bool
	}{device, attached}
}

// publishDir returns a kubelet-style per-volume block publish directory
// holding this pod's target and, optionally, another pod's target.
func publishDir(t *testing.T) (target, sibling string) {
	dir := filepath.Join(t.TempDir(), "volumeDevices", "publish", "pvc-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target, sibling = filepath.Join(dir, "pod-a"), filepath.Join(dir, "pod-b")
	if err := os.WriteFile(sibling, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return target, sibling
}

func TestAttachBlockLoopDeviceMode(t *testing.T) {
	const backing = "/tmp/share/csi/pvc-1"
	for _, tc := range []struct {
		name         string
		host         fakeBlockHost
		readOnly     bool
		siblingInUse bool
		wantCode     codes.Code
		wantDevice   string
		wantAttached bool
		wantCleanup  []string
	}{
		{name: "fresh writable", host: fakeBlockHost{attaches: nil, readOnly: map[string]bool{"/dev/loop1": false}},
			wantCode: codes.OK, wantDevice: "/dev/loop1", wantAttached: true},
		{name: "fresh read-only", host: fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": true}}, readOnly: true,
			wantCode: codes.OK, wantDevice: "/dev/loop1", wantAttached: true},
		{name: "fresh writable fell back to read-only", host: fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": true}},
			wantCode: codes.Internal, wantCleanup: []string{"/dev/loop1"}},
		{name: "reused matching device", host: fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": false}},
			wantCode: codes.OK, wantDevice: "/dev/loop1", wantAttached: false},
		{name: "reused writable device for read-only publish while another pod uses it", siblingInUse: true, readOnly: true,
			host: fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": false}}, wantCode: codes.FailedPrecondition},
		{name: "reused read-only device for writable publish while another pod uses it", siblingInUse: true,
			host: fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": true}}, wantCode: codes.FailedPrecondition},
		{name: "unused leftover in the wrong mode is replaced",
			host:     fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": true, "/dev/loop2": false}},
			wantCode: codes.OK, wantDevice: "/dev/loop2", wantAttached: true, wantCleanup: []string{"/dev/loop1"}},
		{name: "replacement also comes back read-only",
			host:     fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": true, "/dev/loop2": true}},
			wantCode: codes.Internal, wantCleanup: []string{"/dev/loop1", "/dev/loop2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.host
			reused := strings.HasPrefix(tc.name, "reused") || strings.Contains(tc.name, "leftover") || strings.Contains(tc.name, "replacement")
			h.attaches = append(h.attaches, attach("/dev/loop1", !reused))
			h.attaches = append(h.attaches, attach("/dev/loop2", true))
			target, sibling := publishDir(t)
			h.numbers = map[string]uint64{"/dev/loop1": 0x701, "/dev/loop2": 0x702}
			if tc.siblingInUse {
				h.numbers[sibling] = 0x701
			}
			useFakeBlockHost(t, &h)

			device, attached, err := (&CSIDriver{}).attachBlockLoopDevice(context.Background(), backing, target, tc.readOnly)
			if status.Code(err) != tc.wantCode {
				t.Fatalf("code = %s, want %s (err: %v)", status.Code(err), tc.wantCode, err)
			}
			if device != tc.wantDevice || attached != tc.wantAttached {
				t.Fatalf("device=%q attached=%v, want %q %v", device, attached, tc.wantDevice, tc.wantAttached)
			}
			if strings.Join(h.cleanedUp, " ") != strings.Join(tc.wantCleanup, " ") {
				t.Fatalf("cleaned up %v, want %v", h.cleanedUp, tc.wantCleanup)
			}
		})
	}
}

func blockPublishRequest(target string, readOnly bool) *csi.NodePublishVolumeRequest {
	return &csi.NodePublishVolumeRequest{
		VolumeId: "/share/pvc-1", TargetPath: target, Readonly: readOnly,
		VolumeContext:    map[string]string{"blockBackingShareName": "share"},
		VolumeCapability: &csi.VolumeCapability{AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}}},
	}
}

func TestNodePublishBlockBindFailureKeepsSharedDevice(t *testing.T) {
	target, _ := publishDir(t)
	h := fakeBlockHost{readOnly: map[string]bool{"/dev/loop1": false}, bindErr: status.Error(codes.Internal, "bind failed")}
	h.attaches = append(h.attaches, attach("/dev/loop1", false))
	useFakeBlockHost(t, &h)
	isMountPoint = func(string) (bool, error) { return false, nil }

	d := &CSIDriver{volumeLocks: make(map[string]*keyLock)}
	if _, err := d.NodePublishVolume(context.Background(), blockPublishRequest(target, false)); err == nil {
		t.Fatal("expected the bind failure to surface")
	} else {
		t.Logf("publish error: %v", err)
	}
	if len(h.cleanedUp) != 0 {
		t.Fatalf("detached reused device %v after a failed bind", h.cleanedUp)
	}
}

func TestNodePublishBlockRepublishVerifiesMode(t *testing.T) {
	for _, tc := range []struct {
		targetRO, readOnly bool
		wantCode           codes.Code
	}{
		{false, false, codes.OK},
		{true, true, codes.OK},
		{true, false, codes.AlreadyExists},
		{false, true, codes.AlreadyExists},
	} {
		target, _ := publishDir(t)
		h := fakeBlockHost{readOnly: map[string]bool{target: tc.targetRO}}
		useFakeBlockHost(t, &h)
		isMountPoint = func(string) (bool, error) { return true, nil }

		d := &CSIDriver{volumeLocks: make(map[string]*keyLock)}
		_, err := d.NodePublishVolume(context.Background(), blockPublishRequest(target, tc.readOnly))
		if status.Code(err) != tc.wantCode {
			t.Errorf("target read-only=%v, request read-only=%v: code %s, want %s (err: %v)",
				tc.targetRO, tc.readOnly, status.Code(err), tc.wantCode, err)
		}
	}
}

func TestUnpublishBlockKeepsDeviceUsedByAnotherPod(t *testing.T) {
	for _, otherPodUsesDevice := range []bool{true, false} {
		target, sibling := publishDir(t)
		if err := os.WriteFile(target, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		// A regular file has device number 0, so the driver resolves /dev/loop0.
		h := fakeBlockHost{numbers: map[string]uint64{"/dev/loop0": 0x700}}
		if otherPodUsesDevice {
			h.numbers[sibling] = 0x700
		}
		useFakeBlockHost(t, &h)
		origExec := common.ExecCommand
		var commands []string
		common.ExecCommand = func(command string, args ...string) ([]byte, error) {
			commands = append(commands, command+" "+strings.Join(args, " "))
			return nil, nil
		}

		err := (&CSIDriver{volumeLocks: make(map[string]*keyLock)}).unpublishFileBackedVolume(context.Background(), "/share/pvc-1", target)
		common.ExecCommand = origExec
		if err != nil {
			t.Fatal(err)
		}
		detached := false
		for _, c := range commands {
			if c == "losetup -d /dev/loop0" {
				detached = true
			}
		}
		if detached == otherPodUsesDevice {
			t.Errorf("other pod uses device=%v: detached=%v (commands %v)", otherPodUsesDevice, detached, commands)
		}
	}
}

func TestBlockDeviceUsedByOtherTargetsIgnoresItselfAndPlaceholders(t *testing.T) {
	target, sibling := publishDir(t)
	h := fakeBlockHost{numbers: map[string]uint64{"/dev/loop1": 0x701, target: 0x701}}
	useFakeBlockHost(t, &h)
	if inUse, err := blockDeviceUsedByOtherTargets("/dev/loop1", target); err != nil || inUse {
		t.Fatalf("only this target and a placeholder: inUse=%v err=%v", inUse, err)
	}
	h.numbers[sibling] = 0x702
	if inUse, _ := blockDeviceUsedByOtherTargets("/dev/loop1", target); inUse {
		t.Fatal("a sibling bound to a different device counted as a user")
	}
	if inUse, err := blockDeviceUsedByOtherTargets("/dev/loop1", filepath.Join(t.TempDir(), "gone", "pod-a")); err != nil || inUse {
		t.Fatalf("missing publish directory: inUse=%v err=%v", inUse, err)
	}
}
