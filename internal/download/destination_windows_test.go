package download

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsPublicationPath(t *testing.T) {
	longName := strings.Repeat(`dir\`, 72) + "file"
	for _, tc := range []struct{ name, input, want string }{
		{"drive", `C:\` + longName, `\\?\C:\` + longName},
		{"UNC", `\\server\share\` + longName, `\\?\UNC\server\share\` + longName},
		{"extended drive", `\\?\C:\` + longName, `\\?\C:\` + longName},
		{"extended UNC", `\\?\UNC\server\share\` + longName, `\\?\UNC\server\share\` + longName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := windowsPublicationPath(tc.input)
			if err != nil || got != tc.want {
				t.Fatalf("path = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestWindowsPublishesToLongPath(t *testing.T) {
	t.Run("drive", func(t *testing.T) { checkWindowsLongPublication(t, t.TempDir()) })
	t.Run("UNC", func(t *testing.T) {
		// Set to a writable directory on an ACL-capable SMB share in native runs.
		root := os.Getenv("RDTUI_TEST_UNC_DIR")
		if root == "" {
			t.Skip("RDTUI_TEST_UNC_DIR not configured")
		}
		if !strings.HasPrefix(root, `\\`) {
			t.Fatal("RDTUI_TEST_UNC_DIR must be a UNC path")
		}
		dir, err := os.MkdirTemp(root, "rdtui-publication-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
		checkWindowsLongPublication(t, dir)
	})
}

func checkWindowsLongPublication(t *testing.T, root string) {
	t.Helper()
	dir := root
	for len(dir) < 320 {
		dir = filepath.Join(dir, strings.Repeat("d", 60))
	}
	final := filepath.Join(dir, "final")
	for _, tc := range []struct {
		name    string
		replace bool
	}{
		{"create", false},
		{"replace", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := stageWindowsTestPayload(t, final, tc.name, tc.replace)
			if !strings.HasPrefix(dest.Path(), `\\?\`) {
				t.Fatalf("staged path is not extended: %q", dest.Path())
			}
			if err := dest.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertWindowsFileContents(t, final, tc.name)
		})
	}
}

func TestWindowsReplacementPreservesDACL(t *testing.T) {
	final := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(final, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Grant Builtin Users explicit read access distinct from the staging DACL.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)(A;;FR;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(final, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	want := windowsTestDACL(t, final)
	dest := stageWindowsTestPayload(t, final, "replacement", true)
	if acl := windowsTestDACL(t, dest.Path()); strings.Contains(acl, ";;;BU)") {
		t.Fatalf("staged file inherited the destination's Builtin Users access: %s", acl)
	}
	if err := dest.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertWindowsFileContents(t, final, "replacement")
	if got := windowsTestDACL(t, final); got != want {
		t.Fatalf("replacement DACL = %s, want %s", got, want)
	}
}

func TestWindowsFailedReplacementLeavesOriginal(t *testing.T) {
	final := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(final, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantDACL := windowsTestDACL(t, final)
	name, err := windows.UTF16PtrFromString(final)
	if err != nil {
		t.Fatal(err)
	}
	locked, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(locked)
	dest := stageWindowsTestPayload(t, final, "replacement", true)
	if err := dest.Publish(t.Context()); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("blocked replacement returned %v", err)
	}
	assertWindowsFileContents(t, final, "original")
	if got := windowsTestDACL(t, final); got != wantDACL {
		t.Fatalf("failed replacement changed original DACL from %s to %s", wantDACL, got)
	}
}

func stageWindowsTestPayload(t *testing.T, final, contents string, replace bool) *Destination {
	t.Helper()
	dest, err := StageDestination(final, replace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dest.Cleanup(); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(dest.Path(), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return dest
}

func assertWindowsFileContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("read %s: %q, %v; want %q", path, got, err, want)
	}
}

func windowsTestDACL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}
