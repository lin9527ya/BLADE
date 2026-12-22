package mobile

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reSnapshotName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,48}$`)

// ValidateSnapshotName rejects unsafe snapshot names before passing them to adb emu or root shell.
func ValidateSnapshotName(name string) error {
	name = strings.TrimSpace(name)
	if !reSnapshotName.MatchString(name) {
		return fmt.Errorf("invalid snapshot name %q (allowed: 1-48 chars [a-zA-Z0-9_-])", name)
	}
	return nil
}

// IsAVDSerial reports whether an Android device serial belongs to an Android Emulator (AVD).
func IsAVDSerial(serial string) bool {
	return strings.HasPrefix(strings.TrimSpace(serial), "emulator-")
}

// SnapshotMode returns the automatic snapshot backend selected for this device ("avd" or "sandbox_tar").
func SnapshotMode(serial string) string {
	if IsAVDSerial(serial) {
		return "avd"
	}
	return "sandbox_tar"
}

// SaveSnapshot saves a named device/app baseline snapshot.
//   - Android AVD emulators (emulator-*): uses `adb -s <serial> emu avd snapshot save <name>`.
//   - Non-AVD rooted devices: stops the target package and archives `/data/data/<pkg>` into
//     `/data/local/tmp/blade_snaps/<pkg>/<name>.tar` so authenticated baselines can be restored rapidly.
func (m *Manager) SaveSnapshot(ctx context.Context, serial, pkg, name string) (*SnapshotInfo, error) {
	if err := ValidateDeviceSerial(serial); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if err := ValidateSnapshotName(name); err != nil {
		return nil, err
	}
	pkg = strings.TrimSpace(pkg)

	if IsAVDSerial(serial) {
		out, stderr, code, err := m.runADBDevice(ctx, serial, "emu", "avd", "snapshot", "save", name)
		combined := strings.TrimSpace(out + " " + stderr)
		if err != nil || code != 0 || strings.Contains(strings.ToUpper(combined), "KO:") {
			return nil, fmt.Errorf("avd snapshot save failed: %s (%v)", combined, err)
		}
		return &SnapshotInfo{
			Name:      name,
			Mode:      "avd",
			Serial:    serial,
			Package:   pkg,
			CreatedAt: time.Now().UTC(),
		}, nil
	}

	if err := ValidatePackageName(pkg); err != nil {
		return nil, fmt.Errorf("rooted device sandbox snapshot requires valid package name: %w", err)
	}
	snapDir := "/data/local/tmp/blade_snaps/" + pkg
	snapPath := snapDir + "/" + name + ".tar"
	script := fmt.Sprintf(`set -e
am force-stop %s >/dev/null 2>&1 || true
mkdir -p %s
if [ ! -d /data/data/%s ]; then
  echo "ERR_NO_PKG_DIR"
  exit 2
fi
tar -cf %s -C /data/data %s
wc -c < %s
`, shellQuote(pkg), shellQuote(snapDir), pkg, shellQuote(snapPath), shellQuote(pkg), shellQuote(snapPath))

	out, stderr, code, err := m.runRootShell(ctx, serial, script)
	combined := strings.TrimSpace(out + " " + stderr)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("sandbox tar snapshot save failed (root required): %s (%v)", combined, err)
	}
	var sizeBytes int64
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if n, perr := strconv.ParseInt(strings.TrimSpace(line), 10, 64); perr == nil && n >= 0 {
			sizeBytes = n
		}
	}
	return &SnapshotInfo{
		Name:      name,
		Mode:      "sandbox_tar",
		Serial:    serial,
		Package:   pkg,
		Path:      snapPath,
		SizeBytes: sizeBytes,
		CreatedAt: time.Now().UTC(),
	}, nil
}

// ResetSnapshot restores a previously saved snapshot.
//   - Android AVD emulators: `adb -s <serial> emu avd snapshot load <name>`.
//   - Non-AVD rooted devices: `am force-stop <pkg>`, preserves original UID/GID of `/data/data/<pkg>`,
//     extracts the tarball, restores ownership & SELinux context (`restorecon -R`), and optionally relaunches.
func (m *Manager) ResetSnapshot(ctx context.Context, serial, pkg, name string) error {
	if err := ValidateDeviceSerial(serial); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if err := ValidateSnapshotName(name); err != nil {
		return err
	}
	pkg = strings.TrimSpace(pkg)

	if IsAVDSerial(serial) {
		out, stderr, code, err := m.runADBDevice(ctx, serial, "emu", "avd", "snapshot", "load", name)
		combined := strings.TrimSpace(out + " " + stderr)
		if err != nil || code != 0 || strings.Contains(strings.ToUpper(combined), "KO:") {
			return fmt.Errorf("avd snapshot load failed: %s (%v)", combined, err)
		}
		return nil
	}

	if err := ValidatePackageName(pkg); err != nil {
		return fmt.Errorf("rooted device sandbox snapshot reset requires valid package name: %w", err)
	}
	snapPath := "/data/local/tmp/blade_snaps/" + pkg + "/" + name + ".tar"
	script := fmt.Sprintf(`set -e
if [ ! -f %s ]; then
  echo "ERR_SNAPSHOT_NOT_FOUND"
  exit 3
fi
am force-stop %s >/dev/null 2>&1 || true
OWNER=$(stat -c '%%u:%%g' /data/data/%s 2>/dev/null || true)
rm -rf /data/data/%s/*
tar -xf %s -C /data/data
if [ -n "$OWNER" ]; then
  chown -R "$OWNER" /data/data/%s 2>/dev/null || true
fi
restorecon -R /data/data/%s >/dev/null 2>&1 || true
echo "OK"
`, shellQuote(snapPath), shellQuote(pkg), pkg, pkg, shellQuote(snapPath), pkg, pkg)

	out, stderr, code, err := m.runRootShell(ctx, serial, script)
	combined := strings.TrimSpace(out + " " + stderr)
	if err != nil || code != 0 {
		return fmt.Errorf("sandbox tar snapshot reset failed (root required): %s (%v)", combined, err)
	}
	return nil
}

// ListSnapshots lists available snapshots for an AVD emulator or rooted device package.
func (m *Manager) ListSnapshots(ctx context.Context, serial, pkg string) ([]SnapshotInfo, error) {
	if err := ValidateDeviceSerial(serial); err != nil {
		return nil, err
	}
	pkg = strings.TrimSpace(pkg)
	if IsAVDSerial(serial) {
		out, stderr, code, err := m.runADBDevice(ctx, serial, "emu", "avd", "snapshot", "list")
		if err != nil || code != 0 {
			return nil, fmt.Errorf("avd snapshot list failed: %s %s (%v)", strings.TrimSpace(out), strings.TrimSpace(stderr), err)
		}
		var list []SnapshotInfo
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "List of snapshots") || strings.HasPrefix(line, "ID") || strings.EqualFold(line, "OK") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			// Typical qemu output: "<ID> <TAG> <VM_SIZE> <DATE> <TIME> <VM_CLOCK>"
			tag := fields[1]
			if !reSnapshotName.MatchString(tag) {
				continue
			}
			list = append(list, SnapshotInfo{
				Name:    tag,
				Mode:    "avd",
				Serial:  serial,
				Package: pkg,
			})
		}
		return list, nil
	}

	if err := ValidatePackageName(pkg); err != nil {
		return nil, nil
	}
	snapDir := "/data/local/tmp/blade_snaps/" + pkg
	script := fmt.Sprintf(`if [ -d %s ]; then
  for f in %s/*.tar; do
    [ -f "$f" ] || continue
    SZ=$(wc -c < "$f" 2>/dev/null || echo 0)
    MT=$(stat -c '%%Y' "$f" 2>/dev/null || echo 0)
    echo "$(basename "$f" .tar)|$SZ|$MT|$f"
  done
fi
`, shellQuote(snapDir), snapDir)
	out, _, code, err := m.runRootShell(ctx, serial, script)
	if err != nil || code != 0 {
		return nil, nil
	}
	var list []SnapshotInfo
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 4)
		if len(parts) < 4 || !reSnapshotName.MatchString(parts[0]) {
			continue
		}
		sz, _ := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		mt, _ := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
		var ts time.Time
		if mt > 0 {
			ts = time.Unix(mt, 0).UTC()
		}
		list = append(list, SnapshotInfo{
			Name:      parts[0],
			Mode:      "sandbox_tar",
			Serial:    serial,
			Package:   pkg,
			Path:      parts[3],
			SizeBytes: sz,
			CreatedAt: ts,
		})
	}
	return list, nil
}
