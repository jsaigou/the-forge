// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package collector

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSettingsFilePortRefusesAFIFOWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "settings.yaml")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if port, ok := settingsFilePort(fifo); ok {
		t.Fatalf("got port %d from a FIFO", port)
	}
}

func writeProcFile(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPortArgResolvesARelativeConfigAgainstTheProcessCwd(t *testing.T) {
	root := t.TempDir()
	writeProcFile(t, root, "7/cmdline", "radiance\x00--config\x00settings.yaml\x00")
	writeProcFile(t, root, "7/cwd/settings.yaml", "server:\n  port: 8131\n")
	if port, ok := (Proc{Root: root}).PortArg(7); !ok || port != 8131 {
		t.Fatalf("PortArg = %d, %v; want 8131", port, ok)
	}
}

// drm-client-id is unique only within one device, so two cards can both report client 1.
func TestGPUMemoryCountsTheSameClientIDOnTwoDevices(t *testing.T) {
	root := t.TempDir()
	for fd, pdev := range map[string]string{"3": "0000:01:00.0", "4": "0000:02:00.0", "5": "0000:02:00.0"} {
		writeProcFile(t, root, "7/fdinfo/"+fd, "drm-driver:\tamdgpu\ndrm-pdev:\t"+pdev+"\ndrm-client-id:\t1\ndrm-memory-vram:\t1 KiB\n")
	}
	if got := (Proc{Root: root}).GPUMemoryBytes(7); got != 2048 {
		t.Fatalf("GPUMemoryBytes = %v, want 2048", got)
	}
}
