package debug

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOpenLogWindowsReplacesLegacyACL(t *testing.T) {
	testOpenWindowsLog(t, false)
}

func TestOpenLogWindowsKeepsLoggingWhenOldFileIsLocked(t *testing.T) {
	testOpenWindowsLog(t, true)
}

func testOpenWindowsLog(t *testing.T, holdOldFile bool) {
	t.Helper()
	dir := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)(A;OICI;FR;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "debug.log")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if holdOldFile {
		old, err := os.Open(path) // No FILE_SHARE_DELETE; replacement must not truncate it.
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = old.Close() }()
	}
	file, err := openLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if _, err := file.WriteString("new diagnostics"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	actual := file.Name()
	if holdOldFile {
		if actual == path {
			t.Fatal("reused the locked log")
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
			t.Fatalf("locked log: %q, %v", got, err)
		}
	} else if actual != path {
		t.Fatalf("published log = %q, want %q", actual, path)
	}
	if got, err := os.ReadFile(actual); err != nil || string(got) != "new diagnostics" {
		t.Fatalf("new log: %q, %v", got, err)
	}
	got, err := windows.GetNamedSecurityInfo(actual, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if acl := got.String(); !strings.HasPrefix(acl, "D:P") || strings.Contains(acl, ";;;BU)") {
		t.Fatalf("log inherited a shared DACL: %s", acl)
	}
}
