package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The bundled launcher picks a binary from uname. On Windows ARM an x64 Git
// Bash reports x86_64 for the machine, and only the system name says ARM64:
// the emulated amd64 binary must not be chosen there.
func TestLauncherPicksBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake uname needs a Unix shell")
	}
	launcher, err := os.ReadFile(filepath.Join("..", "..", "bin", "session-index"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ system, machine, want string }{
		{"MINGW64_NT-10.0-26100-ARM64", "x86_64", "windows-arm64.exe"},
		{"MSYS_NT-10.0-26100-ARM64", "x86_64", "windows-arm64.exe"},
		{"MINGW64_NT-10.0-26100", "x86_64", "windows-amd64.exe"},
		{"MINGW64_NT-10.0-26100-ARM64", "aarch64", "windows-arm64.exe"},
		{"Linux", "x86_64", "linux-amd64"},
		{"Darwin", "arm64", "darwin-arm64"},
	} {
		dir := t.TempDir()
		write := func(name, body string) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		write("session-index", string(launcher))
		write("uname", "#!/bin/sh\nif [ \"$1\" = -m ]; then echo "+c.machine+"; else echo "+c.system+"; fi\n")
		for _, p := range []string{"windows-arm64.exe", "windows-amd64.exe", "linux-amd64", "darwin-arm64"} {
			write("session-index-"+p, "#!/bin/sh\necho "+p+"\n")
		}
		cmd := exec.Command("sh", filepath.Join(dir, "session-index"))
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != c.want {
			t.Errorf("uname %s %s: ran %q (%v), want %q", c.system, c.machine, got, err, c.want)
		}
	}
}
