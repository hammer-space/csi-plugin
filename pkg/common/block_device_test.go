package common

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBlockDeviceReadOnlyByNumber(t *testing.T) {
	original := sysDevBlock
	t.Cleanup(func() { sysDevBlock = original })
	sysDevBlock = t.TempDir()
	for dev, content := range map[string]string{"7:1": "0\n", "7:2": "1\n", "7:3": "x\n"} {
		if err := os.MkdirAll(filepath.Join(sysDevBlock, dev), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sysDevBlock, dev, "ro"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if ro, err := blockDeviceReadOnlyByNumber(7, 1); err != nil || ro {
		t.Fatalf("7:1 = %v, %v; want writable", ro, err)
	}
	if ro, err := blockDeviceReadOnlyByNumber(7, 2); err != nil || !ro {
		t.Fatalf("7:2 = %v, %v; want read-only", ro, err)
	}
	if _, err := blockDeviceReadOnlyByNumber(7, 3); err == nil {
		t.Fatal("7:3: expected an error for an unknown mode")
	}
	if _, err := blockDeviceReadOnlyByNumber(7, 9); err == nil {
		t.Fatal("7:9: expected an error for a missing device")
	}
}

func TestBlockDeviceNumberRejectsNonDevice(t *testing.T) {
	if _, err := BlockDeviceNumber(t.TempDir()); err == nil {
		t.Fatal("expected an error for a directory")
	}
}
