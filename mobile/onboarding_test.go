package mobile

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListInstalledPackagesAndPullAPK(t *testing.T) {
	m := NewManager("")
	m.runner = func(ctx context.Context, env []string, name string, args ...string) (string, string, int, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "pm list packages -3"):
			return "package:com.z.shop\npackage:com.a.bank\npackage:invalid\n", "", 0, nil
		case strings.Contains(joined, "pm path com.a.bank"):
			return "package:/data/app/~~abc/com.a.bank/base.apk\n", "", 0, nil
		case strings.Contains(joined, "pm path com.z.shop"):
			return "package:/data/app/~~xyz/com.z.shop/base.apk\npackage:/data/app/~~xyz/com.z.shop/split_config.arm64_v8a.apk\n", "", 0, nil
		case strings.Contains(joined, " pull "):
			local := args[len(args)-1]
			if err := os.WriteFile(local, []byte("PK\x03\x04dummy-apk"), 0o600); err != nil {
				return "", err.Error(), 1, err
			}
			return "1 file pulled", "", 0, nil
		}
		return "", "", 0, nil
	}

	pkgs, err := m.ListInstalledPackages(context.Background(), "emulator-5554", false)
	if err != nil {
		t.Fatalf("ListInstalledPackages failed: %v", err)
	}
	if len(pkgs) != 2 || pkgs[0].PackageName != "com.a.bank" || pkgs[1].PackageName != "com.z.shop" {
		t.Fatalf("unexpected packages: %+v", pkgs)
	}

	// Single APK pull
	dst := t.TempDir()
	singlePath, count1, err := m.PullPackageAPK(context.Background(), "emulator-5554", "com.a.bank", dst)
	if err != nil || count1 != 1 || filepath.Base(singlePath) != "com.a.bank.apk" {
		t.Fatalf("single PullPackageAPK failed: path=%q count=%d err=%v", singlePath, count1, err)
	}

	// Split APKs pull -> bundled into .apks zip
	splitPath, count2, err := m.PullPackageAPK(context.Background(), "emulator-5554", "com.z.shop", dst)
	if err != nil || count2 != 2 || filepath.Base(splitPath) != "com.z.shop.apks" {
		t.Fatalf("split PullPackageAPK failed: path=%q count=%d err=%v", splitPath, count2, err)
	}
	zr, err := zip.OpenReader(splitPath)
	if err != nil {
		t.Fatalf("open bundled .apks: %v", err)
	}
	defer zr.Close()
	if len(zr.File) != 2 {
		t.Fatalf("expected 2 apks inside .apks bundle, got %d", len(zr.File))
	}
}

func TestBuildPreflightReport(t *testing.T) {
	rep := BuildPreflightReport(PreflightInput{
		ProxyEnabled:   true,
		ProxyAddr:      "127.0.0.1:9899",
		CAReady:        true,
		SamplePlatform: "ios",
		SampleCount:    1,
		ScopeHostCount: 0,
		Packers:        []string{"360加固"},
		Frameworks:     []string{"Flutter"},
		BoundDevice: &DeviceInfo{
			Serial:         "emulator-5554",
			Platform:       PlatformAndroid,
			Model:          "Pixel 7",
			OSVersion:      "14",
			State:          "online",
			Rooted:         true,
			SystemCAStatus: "none",
		},
		LookPathFn: func(file string) (string, error) {
			if file == "adb" || file == "jadx" {
				return "/usr/bin/" + file, nil
			}
			return "", os.ErrNotExist
		},
	})
	if !rep.Ready || !rep.ReadyForDyn {
		t.Fatalf("expected ready & ready_for_dynamic, got %+v", rep)
	}
	if len(rep.Warnings) < 3 {
		t.Fatalf("expected platform mismatch + empty scope + packer + flutter warnings, got %+v", rep.Warnings)
	}
}
