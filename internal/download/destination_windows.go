package download

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func makeStageDir(dir string) (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	// Win32 mode bits do not protect the payload. Create the staging directory
	// with an inheritable private DACL before either downloader opens a file.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)")
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	for {
		path, err := windowsPublicationPath(filepath.Join(dir, ".rdtui-download-"+rand.Text()))
		if err != nil {
			return "", err
		}
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return "", err
		}
		if err := windows.CreateDirectory(name, &sa); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", err
		}
		return path, nil
	}
}

func publishFile(staged, final string, replace bool) error {
	staged, err := windowsPublicationPath(staged)
	if err != nil {
		return err
	}
	from, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return err
	}
	to, err := windowsPublicationName(final)
	if err != nil {
		return err
	}
	if !replace {
		return windows.MoveFileEx(from, to, 0)
	}

	old, err := openPublicationFile(to, windows.READ_CONTROL)
	if errors.Is(err, os.ErrNotExist) {
		// Don't clobber a file which appears after the absence check.
		return windows.MoveFileEx(from, to, 0)
	}
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(old, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	_ = windows.CloseHandle(old)
	if err != nil {
		return fmt.Errorf("read destination DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read destination DACL: %w", err)
	}

	// The payload is complete. Protect the copied DACL from inheriting
	// the private staging directory's ACEs. This copies discretionary
	// permissions, not ownership or auditing policy.
	err = windows.SetNamedSecurityInfo(staged, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
	if err != nil {
		return fmt.Errorf("preserve destination DACL: %w", err)
	}
	// Only the same-volume rename changes the destination. Unlike
	// ReplaceFileW, this has no partially completed backup/merge steps.
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING)
}

func openPublicationFile(name *uint16, access uint32) (windows.Handle, error) {
	handle, err := windows.CreateFile(name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return 0, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		_ = windows.CloseHandle(handle)
		return 0, errors.New("expected a regular file")
	}
	return handle, nil
}

func windowsPublicationName(path string) (*uint16, error) {
	path, err := windowsPublicationPath(path)
	if err != nil {
		return nil, err
	}
	return windows.UTF16PtrFromString(path)
}

func windowsPublicationPath(path string) (string, error) {
	path = filepath.FromSlash(path)
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path, nil
	}
	if filepath.IsAbs(path) {
		path = filepath.Clean(path)
	} else {
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return "", err
		}
	}
	// Reserve room for the payload and backend control-file suffix when
	// returning a staging directory to a downloader without long-path opt-in.
	if len(path) < 240 {
		return path, nil
	}
	if unc, ok := strings.CutPrefix(path, `\\`); ok {
		return `\\?\UNC\` + unc, nil
	}
	return `\\?\` + path, nil
}
