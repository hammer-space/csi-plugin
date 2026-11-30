package common

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// sysDevBlock is a variable so tests can point it at a fake sysfs tree.
var sysDevBlock = "/sys/dev/block"

// BlockDeviceNumber returns the device number a block device node refers to.
func BlockDeviceNumber(path string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return 0, fmt.Errorf("%s is not a block device", path)
	}
	return uint64(st.Rdev), nil
}

// BlockDeviceReadOnly reports whether the kernel treats the block device at
// path (a device node, or a bind mount of one) as read-only. For a loop
// device this is the mode it was attached with, including the read-only
// fallback losetup applies silently when the backing file cannot be opened
// for writing.
func BlockDeviceReadOnly(path string) (bool, error) {
	dev, err := BlockDeviceNumber(path)
	if err != nil {
		return false, err
	}
	return blockDeviceReadOnlyByNumber(unix.Major(dev), unix.Minor(dev))
}

func blockDeviceReadOnlyByNumber(major, minor uint32) (bool, error) {
	data, err := os.ReadFile(filepath.Join(sysDevBlock, fmt.Sprintf("%d:%d", major, minor), "ro"))
	if err != nil {
		return false, fmt.Errorf("read access mode of device %d:%d: %w", major, minor, err)
	}
	switch strings.TrimSpace(string(data)) {
	case "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("unexpected access mode %q for device %d:%d", strings.TrimSpace(string(data)), major, minor)
	}
}
