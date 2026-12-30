package cli

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"path/filepath"
	"strconv"
)

// SHA-256 of sidecarDefaultAbiDigest's canonical input in sidecar_grant_auth.dart.
const sidecarABI = "f6a3e5e73a56038ca21d9ff9a9b1dd188495686bac7a62635469debccc7e633b"

// Host owns both children. Its supervisor supplies STARRY_HOST_ORIGIN after
// binding the Host listener and forwards the per-launch secret to both children.
func v1CompanionArgs(base, root, workspaceID string, hostPort int) ([]string, error) {
	var args []string
	var libraryURL string
	var reservations []net.Listener
	defer func() {
		for _, l := range reservations {
			_ = l.Close()
		}
	}()
	for _, c := range []struct{ kind, program, state string }{
		{"sidecar", "starry-library-host", "sidecar-library"},
		{"gateway", "starry-dsh-gateway", "dsh-gateway"},
	} {
		var port int
		for {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				return nil, err
			}
			reservations = append(reservations, listener)
			port = listener.Addr().(*net.TCPAddr).Port
			if port != hostPort {
				break
			}
		}
		value := strconv.Itoa(port)
		prefix := "--" + c.kind
		args = append(args, prefix+"-cmd", filepath.Join(base, programName(c.program)),
			prefix+"-url", "http://127.0.0.1:"+value)
		child := []string{"--state-dir", filepath.Join(root, c.state), "--port", value,
			"--workspace-id", workspaceID, "--abi-digest", sidecarABI}
		if c.kind == "sidecar" {
			libraryURL = "http://127.0.0.1:" + value
		} else {
			child = append(child, "--library-dir", filepath.Join(root, "sidecar-library"), "--library-url", libraryURL)
		}
		for _, arg := range child {
			args = append(args, prefix+"-arg", arg)
		}
	}
	return append(args, "--sidecar-abi-digest", sidecarABI), nil
}

func hostProcessEnvironment(argv []string) []string {
	env := localHostEnvironment()
	if len(argv) > 0 && argv[0] == "--v1-http-host" {
		for i := 1; i+1 < len(argv); i += 2 {
			if argv[i] == "--sidecar-cmd" {
				var secret [32]byte
				rand.Read(secret[:])
				return append(env, "STARRY_SIDECAR_BOOT_SECRET="+hex.EncodeToString(secret[:]))
			}
		}
	}
	return env
}
