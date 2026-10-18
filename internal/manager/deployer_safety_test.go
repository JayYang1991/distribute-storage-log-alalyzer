package manager

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRunRemoteCmdPreservesConcurrentOutput(t *testing.T) {
	for _, stderr := range []string{"", strings.Repeat("stderr-line\n", 2048)} {
		t.Run(map[bool]string{true: "empty-stderr", false: "both-streams"}[stderr == ""], func(t *testing.T) {
			stdout := strings.Repeat("stdout-line\n", 2048)
			host, port, cleanup := startMockSSHServerWithHandler(t, func(string) (string, string, uint32) {
				return stdout, stderr, 0
			})
			defer cleanup()
			client, err := createSSHClient(SSHDeployOptions{Host: host, Port: port, Username: "root", Password: "password"})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			for i := 0; i < 25; i++ {
				var output bytes.Buffer
				if err := runRemoteCmd(client, "mock-output", &output); err != nil {
					t.Fatal(err)
				}
				if output.Len() != len(stdout)+len(stderr) || strings.Count(output.String(), "stdout-line\n") != 2048 || strings.Count(output.String(), "stderr-line\n") != strings.Count(stderr, "stderr-line\n") {
					t.Fatalf("iteration %d: lost or corrupted SSH output (%d bytes)", i, output.Len())
				}
			}
		})
	}
}

func TestDeploySafetyProbeFailureStopsBeforeMutation(t *testing.T) {
	cases := []struct {
		name, systemOut, systemErr, diskOut string
		systemStatus, diskStatus            uint32
	}{
		{name: "system-command-failure", systemOut: "vda\nvda1\n", systemStatus: 1},
		{name: "system-empty"},
		{name: "system-stderr-only", systemErr: "vda\nvda1\n"},
		{name: "disk-command-failure", systemOut: "vda\nvda1\n", diskOut: "vdb\n", diskStatus: 1},
		{name: "disk-empty", systemOut: "vda\nvda1\n"},
		{name: "system-mount", systemOut: "vda\nvda1\n", diskOut: "vdb /boot ext4\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var unexpected []string
			host, port, cleanup := startMockSSHServerWithHandler(t, func(cmd string) (string, string, uint32) {
				if strings.Contains(cmd, "findmnt") {
					return tc.systemOut, tc.systemErr, tc.systemStatus
				}
				if strings.Contains(cmd, "lsblk -n -o") {
					return tc.diskOut, "disk query failed", tc.diskStatus
				}
				mu.Lock()
				unexpected = append(unexpected, cmd)
				mu.Unlock()
				return "", "unexpected command", 1
			})
			defer cleanup()
			opts := SSHDeployOptions{Host: host, Port: port, Username: "root", Password: "password", DiskDevices: []string{"/dev/vdb"}, FormatDisk: true}
			var output bytes.Buffer
			if err := DeployWorkerViaSSH(opts, &output); err == nil || !strings.Contains(err.Error(), "安全防呆拦截") {
				t.Fatalf("expected safety rejection, got %v", err)
			}
			if tc.name != "system-mount" && strings.HasPrefix(tc.name, "system-") {
				if _, err := DetectRemoteDisks(opts); err == nil {
					t.Fatal("disk discovery must reject an unavailable system-device probe")
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(unexpected) != 0 {
				t.Fatalf("commands ran past the failed safety check: %v", unexpected)
			}
		})
	}
}

// Execute the actual probe shell with fake utilities: no real devices or SSH.
func TestSystemDiskProbePreservesFailures(t *testing.T) {
	dir := t.TempDir()
	stubs := map[string]string{
		"findmnt": `#!/bin/sh
[ "$PROBE_MODE" = missing-source ] && exit 1
for arg do mount=$arg; done
if [ "$mount" = / ]; then echo /dev/root; else echo /dev/boot; fi
`,
		"df": "#!/bin/sh\nexit 1\n",
		"lsblk": `#!/bin/sh
[ "$PROBE_MODE" = lsblk-failure ] && exit 1
if [ "$PROBE_MODE" = empty-root ] && [ "$3" = /dev/root ]; then exit 0; fi
printf 'vda\nvda1\n'
`,
	}
	for name, script := range stubs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"success", "missing-source", "lsblk-failure", "empty-root"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command("sh", "-c", systemDiskProbeCommand)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "PROBE_MODE="+mode)
			output, err := cmd.CombinedOutput()
			if mode == "success" {
				if err != nil || string(output) != "vda\nvda1\n" {
					t.Fatalf("unexpected probe result %q: %v", output, err)
				}
			} else if err == nil {
				t.Fatalf("%s must fail even if later mounts or sort could succeed: %q", mode, output)
			}
		})
	}
}
