package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hammer-space/csi-plugin/pkg/common"
	"github.com/moby/sys/mountinfo"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var publishMounts = mountinfo.GetMounts

func mountsAtPublishTarget(target string) ([]*mountinfo.Info, error) {
	lookup := func(path string) ([]*mountinfo.Info, error) {
		return publishMounts(func(m *mountinfo.Info) (skip, stop bool) {
			return m.Mountpoint != path, false
		})
	}
	target = filepath.Clean(target)
	mounts, err := lookup(target)
	if err != nil || len(mounts) > 0 {
		return mounts, err
	}
	// A kubelet root or the target itself may be a symlink. On a miss,
	// resolve it without calling stat on a potentially unresponsive mount.
	fd, err := unix.Open(target, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	resolved, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return nil, err
	}
	if resolved == target {
		return nil, nil
	}
	return lookup(resolved)
}

// verifyPublishedFilesystemMode checks the kernel's result even when mount(8)
// succeeded: mount may retry a writable request read-only. It returns true
// only when it rolled back this publish's mount and the caller can release
// the backing share if unused.
func verifyPublishedFilesystemMode(targetPath, backingFile string, readOnly, alreadyMounted bool) (bool, error) {
	mounts, err := mountsAtPublishTarget(targetPath)
	if err != nil {
		return false, status.Errorf(codes.Internal, "inspect mount at %s: %v", targetPath, err)
	}
	if len(mounts) != 1 {
		return false, status.Errorf(codes.Internal, "expected one mount at %s, found %d", targetPath, len(mounts))
	}
	m := mounts[0]
	target := m.Mountpoint
	// Linux emits ro/rw first in each field. mountinfo calls the options
	// following the separator VFSOptions; those describe the superblock.
	mountMode, _, _ := strings.Cut(m.Options, ",")
	superMode, _, _ := strings.Cut(m.VFSOptions, ",")
	if (mountMode != "ro" && mountMode != "rw") || (superMode != "ro" && superMode != "rw") {
		return false, status.Errorf(codes.Internal, "unknown mount or superblock access mode at %s: %q, %q", target, mountMode, superMode)
	}
	// A read-only publish must enforce the restriction at this mount even
	// if the underlying filesystem later becomes writable.
	if (readOnly && mountMode == "ro") || (!readOnly && mountMode == "rw" && superMode == "rw") {
		return false, nil
	}
	message := fmt.Sprintf("publish target %s has mount mode %s and superblock mode %s (requested readonly=%t)", target, mountMode, superMode, readOnly)
	if alreadyMounted {
		return false, status.Error(codes.AlreadyExists, message)
	}

	// Only roll back a fresh mount of the requested backing file. Device
	// numbers work even when the backing file has different paths inside
	// and outside the plugin's mount namespace.
	devices, err := common.ExecCommand("losetup", "--list", "--noheadings", "--output", "MAJ:MIN", "--associated", backingFile)
	if err != nil {
		return false, status.Errorf(codes.Internal, "%s; verify loop device for rollback: %v", message, err)
	}
	if !slices.Contains(strings.Fields(string(devices)), fmt.Sprintf("%d:%d", m.Major, m.Minor)) {
		return false, status.Errorf(codes.Internal, "%s; refusing to unmount a device not associated with %s", message, backingFile)
	}
	if _, err := common.ExecCommand("umount", target); err != nil {
		return false, status.Errorf(codes.Internal, "%s; unmount failed: %v", message, err)
	}
	return true, status.Error(codes.Internal, message)
}
