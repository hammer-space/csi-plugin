package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/hammer-space/csi-plugin/pkg/common"
	"github.com/moby/sys/mountinfo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Use the kernel's mountinfo format so the test exercises both option fields
// on opposite sides of the separator and the parser's pathname unescaping.
func publishMountRow(path, mountMode, superMode string) string {
	return fmt.Sprintf("17 5 7:11 / %s %s,relatime shared:8 - xfs /dev/loop11 %s,attr2\n",
		strings.ReplaceAll(path, " ", `\040`), mountMode, superMode)
}

func usePublishMountTable(t *testing.T, table string) {
	t.Helper()
	original := publishMounts
	t.Cleanup(func() { publishMounts = original })
	publishMounts = func(filter mountinfo.FilterFunc) ([]*mountinfo.Info, error) {
		return mountinfo.GetMountsFromReader(strings.NewReader(table), filter)
	}
}

func TestNodePublishFileBackedFilesystemVerifiesRepublishBeforeResize(t *testing.T) {
	originalMountPoint, originalReconcile := isMountPoint, reconcileFilesystem
	t.Cleanup(func() { isMountPoint, reconcileFilesystem = originalMountPoint, originalReconcile })
	isMountPoint = func(string) (bool, error) { return true, nil }
	target := t.TempDir()
	d := &CSIDriver{volumeLocks: make(map[string]*keyLock)}
	for _, tc := range []struct {
		mount, super string
		readOnly     bool
		wantCode     codes.Code
		wantResize   bool
	}{
		{"rw", "rw", false, codes.OK, true},
		{"rw", "ro", false, codes.AlreadyExists, false},
		{"ro", "rw", false, codes.AlreadyExists, false},
		{"ro", "ro", false, codes.AlreadyExists, false},
		{"rw", "rw", true, codes.AlreadyExists, false},
		{"rw", "ro", true, codes.AlreadyExists, false},
		{"ro", "rw", true, codes.OK, false},
		{"ro", "ro", true, codes.OK, false},
	} {
		t.Run(fmt.Sprintf("%s-%s-readonly=%t", tc.mount, tc.super, tc.readOnly), func(t *testing.T) {
			usePublishMountTable(t, publishMountRow(target, tc.mount, tc.super))
			resized := false
			reconcileFilesystem = func(string, string, string) error { resized = true; return nil }
			response, err := d.NodePublishVolume(context.Background(), &csi.NodePublishVolumeRequest{
				VolumeId: "/share/volume", TargetPath: target, Readonly: tc.readOnly,
				VolumeContext: map[string]string{"mountBackingShareName": "share"},
				VolumeCapability: &csi.VolumeCapability{AccessType: &csi.VolumeCapability_Mount{
					Mount: &csi.VolumeCapability_MountVolume{FsType: "xfs"},
				}},
			})
			if status.Code(err) != tc.wantCode || (response != nil) != (tc.wantCode == codes.OK) || resized != tc.wantResize {
				t.Fatalf("response=%v error=%v resized=%v, want %s resized=%v", response, err, resized, tc.wantCode, tc.wantResize)
			}
		})
	}
}

func TestVerifyPublishedFilesystemModeResolvesAliasesOnMiss(t *testing.T) {
	root, alias := t.TempDir(), filepath.Join(t.TempDir(), "kubelet")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	target, leaf := filepath.Join(root, "mount"), filepath.Join(root, "link")
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, leaf); err != nil {
		t.Fatal(err)
	}
	// An exact mountinfo match needs no filesystem access.
	missing := filepath.Join(root, "missing")
	usePublishMountTable(t, publishMountRow(target, "rw", "rw")+publishMountRow(missing, "rw", "rw"))
	for _, path := range []string{missing, filepath.Join(alias, "mount"), leaf} {
		if _, err := verifyPublishedFilesystemMode(path, "/backing/vol", false, true); err != nil {
			t.Errorf("verify target %s: %v", path, err)
		}
	}
}

func TestVerifyPublishedFilesystemModeRollback(t *testing.T) {
	target := filepath.Join(t.TempDir(), "pod mount")
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	row := publishMountRow(target, "rw", "ro")
	backing := "/backing/volume"
	for _, tc := range []struct {
		name, table, devices string
		readOnly, reused     bool
		commandError         string
		wantCode             codes.Code
		wantCommands         string
		unmounted            bool
	}{
		{name: "fresh rw fallback", table: row, devices: "7:10\n7:11\n", wantCode: codes.Internal, wantCommands: "losetup umount", unmounted: true},
		{name: "fresh readonly ignored", table: publishMountRow(target, "rw", "rw"), readOnly: true, devices: "7:11", wantCode: codes.Internal, wantCommands: "losetup umount", unmounted: true},
		{name: "fresh compatible", table: publishMountRow(target, "rw", "rw"), wantCode: codes.OK},
		{name: "reused incompatible", table: row, reused: true, wantCode: codes.AlreadyExists},
		{name: "different loop device", table: row, devices: "7:110", wantCode: codes.Internal, wantCommands: "losetup"},
		{name: "cannot identify loop device", table: row, commandError: "losetup", wantCode: codes.Internal, wantCommands: "losetup"},
		{name: "unmount failed", table: row, devices: "7:11", commandError: "umount", wantCode: codes.Internal, wantCommands: "losetup umount"},
		{name: "only parent mounted", table: publishMountRow(filepath.Dir(target), "rw", "rw"), wantCode: codes.Internal},
		{name: "stacked target", table: row + row, wantCode: codes.Internal},
		{name: "unknown access mode", table: publishMountRow(target, "rw", "sync"), wantCode: codes.Internal},
		{name: "unreadable table on republish", table: "invalid", reused: true, wantCode: codes.Internal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usePublishMountTable(t, tc.table)
			originalExec := common.ExecCommand
			t.Cleanup(func() { common.ExecCommand = originalExec })
			var commands []string
			common.ExecCommand = func(command string, args ...string) ([]byte, error) {
				commands = append(commands, command)
				switch command {
				case "losetup":
					if !slices.Equal(args, []string{"--list", "--noheadings", "--output", "MAJ:MIN", "--associated", backing}) {
						t.Fatalf("unexpected losetup args: %v", args)
					}
				case "umount":
					if !slices.Equal(args, []string{target}) {
						t.Fatalf("unexpected umount args: %v", args)
					}
				default:
					t.Fatalf("unexpected command: %s", command)
				}
				if command == tc.commandError {
					return nil, errors.New("command failed")
				}
				return []byte(tc.devices), nil
			}
			unmounted, err := verifyPublishedFilesystemMode(target, backing, tc.readOnly, tc.reused)
			if status.Code(err) != tc.wantCode || unmounted != tc.unmounted || strings.Join(commands, " ") != tc.wantCommands {
				t.Fatalf("error=%v unmounted=%v commands=%v, want %s unmounted=%v commands=%q", err, unmounted, commands, tc.wantCode, tc.unmounted, tc.wantCommands)
			}
		})
	}
}
