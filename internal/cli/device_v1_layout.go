package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	v1StartLockName       = "cli-start.lock"
	v1StartLockTempPrefix = ".cli-start-"
)

// --workspace already names the desktop instance. Never infer it from HOME,
// the program directory or a previous installation. Only the Rust Host can
// validate the registry, database identities and authority. Do not open a DB.
func v1WorkspaceID(root string) (string, error) {
	invalid := errors.New("select an empty private root or a complete V1 instance with one workspace")
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", invalid
	}
	if len(entries) == 0 {
		return "ws-default", nil
	}
	// A bootstrap record is not proof of an empty instance. A restore also
	// needs the node registry published by --restore-backup --workspace-root.
	var node, volumes bool
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", invalid
		}
		switch entry.Name() {
		case "node.db":
			node = info.Mode().IsRegular() && info.Size() > 0
		case "workspaces":
			volumes = info.IsDir()
		case "runtime", "sidecar-library", "dsh-gateway", "vault", "backups", "cache", "logs", "memory", "skills", ".restore-staging":
			// BLK-10 stages offline restores outside workspaces/ in .restore-staging;
			// require a real non-symlink directory and still enforce node.db + workspaces/<id>.
			if !info.IsDir() {
				return "", invalid
			}
		case "node.db.writer.lock", "node.db-shm", "node.db-wal", "node.db-journal", "AGENTS.md":
			if !info.Mode().IsRegular() {
				return "", invalid
			}
		default:
			return "", invalid
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "runtime", "layout-v1.json")); !os.IsNotExist(err) {
		return "", errors.New("V1 cannot open a legacy Host layout; select a new private workspace")
	}
	if !node || !volumes {
		return "", invalid
	}
	// Even a dead owner must not leave redirected publication targets.
	for _, name := range []string{"local-connection.json", "local-service.json"} {
		info, err := os.Lstat(filepath.Join(root, "runtime", name))
		if !os.IsNotExist(err) && (err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10) {
			return "", invalid
		}
	}
	parent := filepath.Join(root, "workspaces")
	dirs, err := os.ReadDir(parent)
	if err != nil || len(dirs) != 1 || !dirs[0].IsDir() {
		return "", invalid
	}
	id := dirs[0].Name()
	if !utf8.ValidString(id) || id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id || strings.ContainsAny(id, "/\\:\x00") {
		return "", invalid
	}
	dir := filepath.Join(parent, id)
	db, err := os.Lstat(filepath.Join(dir, "engine.db"))
	if err != nil || !db.Mode().IsRegular() || db.Size() == 0 {
		return "", invalid
	}
	for _, name := range []string{"blobs", "blobs/sha256", "blobs/staging"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.IsDir() {
			return "", invalid
		}
	}
	return id, nil
}

// isV1BootstrapLockOnlyRoot reports whether root contains ONLY runtime/cli-start.lock
// (plus any transient .cli-start-* staging files from concurrent starters) created for
// an atomic cold-start of an empty root, with no symlinks or other state.
func isV1BootstrapLockOnlyRoot(root string) bool {
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != "runtime" || !entries[0].IsDir() {
		return false
	}
	rtDir := filepath.Join(root, "runtime")
	rtInfo, err := os.Lstat(rtDir)
	if err != nil || rtInfo.Mode()&os.ModeSymlink != 0 || !rtInfo.IsDir() {
		return false
	}
	rtEntries, err := os.ReadDir(rtDir)
	if err != nil || len(rtEntries) == 0 {
		return false
	}
	hasLock := false
	for _, entry := range rtEntries {
		name := entry.Name()
		info, err := os.Lstat(filepath.Join(rtDir, name))
		if os.IsNotExist(err) && strings.HasPrefix(name, v1StartLockTempPrefix) {
			continue
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false
		}
		if name == v1StartLockName {
			hasLock = true
		} else if !strings.HasPrefix(name, v1StartLockTempPrefix) {
			return false
		}
	}
	return hasLock
}

func isPendingStartRuntimeDir(rtDir string) bool {
	rtEntries, err := os.ReadDir(rtDir)
	if err != nil {
		return false
	}
	for _, entry := range rtEntries {
		if !strings.HasPrefix(entry.Name(), v1StartLockTempPrefix) {
			return false
		}
	}
	return true
}

// publishLockedStartFile atomically creates and locks lockPath before it becomes
// visible at lockPath on Unix, eliminating the window where a late arrival could
// lock cli-start.lock ahead of the empty-root creator.
func publishLockedStartFile(runtimeDir, lockPath string) (*os.File, bool, error) {
	if runtime.GOOS == "windows" {
		return nil, false, nil
	}
	tmp, err := os.CreateTemp(runtimeDir, v1StartLockTempPrefix+"*")
	if err != nil {
		return nil, false, errors.New("cannot stage workspace startup lock")
	}
	tmpPath := tmp.Name()
	if err := lockState(tmp); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return nil, false, errors.New("cannot lock workspace startup lock")
	}
	linkErr := os.Link(tmpPath, lockPath)
	_ = os.Remove(tmpPath)
	if linkErr != nil {
		unlockState(tmp)
		tmp.Close()
		if os.IsExist(linkErr) {
			return nil, false, nil
		}
		return nil, false, errors.New("cannot publish workspace startup lock")
	}
	lstatAfter, statErr1 := os.Lstat(lockPath)
	fstat, statErr2 := tmp.Stat()
	if statErr1 != nil || statErr2 != nil || lstatAfter.Mode()&os.ModeSymlink != 0 || !lstatAfter.Mode().IsRegular() || !os.SameFile(lstatAfter, fstat) || !privateHostPath(lockPath) {
		unlockState(tmp)
		tmp.Close()
		return nil, false, errors.New("select an empty private root or a complete V1 instance with one workspace")
	}
	return tmp, true, nil
}

// v1WorkspaceIDLocked preserves full strict validation while allowing the
// single lock holder that observed an empty root to initialize ws-default
// despite runtime/cli-start.lock now existing on disk.
func v1WorkspaceIDLocked(root string, observedEmpty bool) (string, error) {
	if id, err := v1WorkspaceID(root); err == nil {
		return id, nil
	} else if observedEmpty && isV1BootstrapLockOnlyRoot(root) {
		return "ws-default", nil
	} else {
		return "", err
	}
}

// liveV1HostLock inspects runtime/host.lock for an active external starry-host-desktop owner.
// Rust SingleInstanceLock::acquire_pre_open holds the exclusive OS lock (flock / LockFileEx)
// across the entire Host lifetime (before node.db, through write_metadata, and until Drop,
// intentionally leaving host.lock on disk on Unix after shutdown). An unlocked host.lock is
// therefore never live — even if its stale PID was recycled by the OS to another process.
func liveV1HostLock(_ context.Context, root string) bool {
	return hostLockHeld(filepath.Join(root, "runtime", "host.lock"))
}

// acquireV1StartLock serializes concurrent V1 host-start callers on the same
// canonical private root so cold-start registration and database creation never
// expose an unpublished intermediate directory to racing starters.
// It never creates files inside an invalid or legacy root.
func acquireV1StartLock(ctx context.Context, root string) (*os.File, bool, error) {
	invalid := errors.New("select an empty private root or a complete V1 instance with one workspace")
	runtimeDir := filepath.Join(root, "runtime")
	lockPath := filepath.Join(runtimeDir, v1StartLockName)
	emptyRuntimeDeadline := time.Now().Add(500 * time.Millisecond)
	hostLockDeadline := time.Now().Add(30 * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if _, err := os.Lstat(filepath.Join(runtimeDir, "layout-v1.json")); !os.IsNotExist(err) {
			return nil, false, errors.New("V1 cannot open a legacy Host layout; select a new private workspace")
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			return nil, false, invalid
		}
		observedEmpty := len(entries) == 0
		if observedEmpty {
			if mkErr := os.Mkdir(runtimeDir, 0700); mkErr != nil && !os.IsExist(mkErr) {
				return nil, false, invalid
			}
		} else {
			rtInfo, rtErr := os.Lstat(runtimeDir)
			if !os.IsNotExist(rtErr) && (rtErr != nil || rtInfo.Mode()&os.ModeSymlink != 0 || !rtInfo.IsDir() || !safeHostTree(runtimeDir)) {
				return nil, false, invalid
			}
			_, svcErr := os.Lstat(filepath.Join(runtimeDir, "local-service.json"))
			if svcErr == nil && liveV1HostLock(ctx, root) {
				// Another owner holds host.lock and published discovery; caller will re-run full discovery validation.
				return nil, false, nil
			}
			if os.IsNotExist(svcErr) && liveV1HostLock(ctx, root) {
				if time.Now().Before(hostLockDeadline) {
					select {
					case <-ctx.Done():
						return nil, false, ctx.Err()
					case <-time.After(25 * time.Millisecond):
					}
					continue
				}
				return nil, false, errors.New("Host startup is busy or cancelled; retry discovery")
			}
			_, lockStatErr := os.Lstat(lockPath)
			if lockStatErr == nil {
				// Lock already exists; acquire below without introducing new layout files.
			} else if os.IsNotExist(lockStatErr) {
				if _, idErr := v1WorkspaceID(root); idErr == nil {
					if os.IsNotExist(rtErr) {
						if mkErr := os.Mkdir(runtimeDir, 0700); mkErr != nil && !os.IsExist(mkErr) {
							return nil, false, invalid
						}
					}
				} else if svcErr == nil {
					// Another owner published discovery; caller will re-run full discovery validation.
					return nil, false, nil
				} else if _, raceLockErr := os.Lstat(lockPath); raceLockErr == nil {
					// Another starter created cli-start.lock right after our earlier Lstat.
					continue
				} else if len(entries) == 1 && entries[0].Name() == "runtime" && rtErr == nil && rtInfo.IsDir() {
					if isPendingStartRuntimeDir(runtimeDir) && time.Now().Before(emptyRuntimeDeadline) {
						select {
						case <-ctx.Done():
							return nil, false, ctx.Err()
						case <-time.After(5 * time.Millisecond):
						}
						continue
					}
					if _, raceLockErr := os.Lstat(lockPath); raceLockErr == nil {
						continue
					}
					if _, raceSvcErr := os.Lstat(filepath.Join(runtimeDir, "local-service.json")); raceSvcErr == nil {
						return nil, false, nil
					}
					if liveV1HostLock(ctx, root) {
						continue
					}
					return nil, false, idErr
				} else {
					if _, raceLockErr := os.Lstat(lockPath); raceLockErr == nil {
						continue
					}
					if _, raceSvcErr := os.Lstat(filepath.Join(runtimeDir, "local-service.json")); raceSvcErr == nil {
						return nil, false, nil
					}
					if liveV1HostLock(ctx, root) {
						continue
					}
					return nil, false, idErr
				}
			} else {
				return nil, false, invalid
			}
		}

		rtInfo, rtErr := os.Lstat(runtimeDir)
		if rtErr != nil || rtInfo.Mode()&os.ModeSymlink != 0 || !rtInfo.IsDir() || !safeHostTree(runtimeDir) {
			return nil, false, invalid
		}
		if info, lErr := os.Lstat(lockPath); os.IsNotExist(lErr) {
			if file, published, pubErr := publishLockedStartFile(runtimeDir, lockPath); pubErr != nil {
				return nil, false, pubErr
			} else if published {
				return file, observedEmpty, nil
			}
			// Another process published lockPath concurrently; validate and acquire below.
		} else if lErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !privateHostPath(lockPath) {
			return nil, false, invalid
		}
		if info, lErr := os.Lstat(lockPath); !os.IsNotExist(lErr) {
			if lErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !privateHostPath(lockPath) {
				return nil, false, invalid
			}
		}
		file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, false, errors.New("cannot open workspace startup lock")
		}
		lstatAfter, statErr1 := os.Lstat(lockPath)
		fstat, statErr2 := file.Stat()
		if statErr1 != nil || statErr2 != nil || lstatAfter.Mode()&os.ModeSymlink != 0 || !lstatAfter.Mode().IsRegular() || !os.SameFile(lstatAfter, fstat) || !privateHostPath(lockPath) {
			file.Close()
			return nil, false, invalid
		}
		lockCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		for {
			if lockState(file) == nil {
				cancel()
				return file, observedEmpty, nil
			}
			timer := time.NewTimer(25 * time.Millisecond)
			select {
			case <-lockCtx.Done():
				timer.Stop()
				cancel()
				file.Close()
				return nil, false, errors.New("Host startup is busy or cancelled; retry discovery")
			case <-timer.C:
			}
		}
	}
}
