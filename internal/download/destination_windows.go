package download

import (
	"context"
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
	dir, err := windowsPublicationPath(dir)
	if err != nil {
		return "", err
	}
	owner, err := windowsStageOwner(dir)
	if err != nil {
		return "", err
	}
	// Win32 mode bits do not protect the payload. Create the staging directory
	// with an inheritable private DACL before either downloader opens a file.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + owner.String() + ")(A;OICI;FA;;;SY)")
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
		if err := checkPrivateWindowsStage(path, owner); err != nil {
			return "", errors.Join(err, os.Remove(path))
		}
		return path, nil
	}
}

func windowsStageOwner(dir string) (*windows.SID, error) {
	volume := filepath.VolumeName(dir)
	if strings.HasPrefix(volume, `\\?\`) || strings.HasPrefix(volume, `\\.\`) {
		volume = volume[4:]
		if len(volume) >= 4 && strings.EqualFold(volume[:4], `UNC\`) {
			volume = `\\` + volume[4:]
		}
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(volume, `\\`) && windows.GetDriveType(root) != windows.DRIVE_REMOTE {
		user, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return nil, err
		}
		return user.User.Sid, nil
	}
	// An SMB connection may authenticate as someone other than the current
	// process user. Ask the server who owns an ordinary newly created file;
	// never expose the stage to the parent directory's ordinary ACL instead.
	sd, err := ordinaryWindowsFileSecurity(dir, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return nil, fmt.Errorf("determine SMB file owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return nil, err
	}
	if owner == nil || !owner.IsValid() {
		return nil, errors.New("SMB file has no valid owner SID")
	}
	return owner, nil
}

func checkPrivateWindowsStage(path string, owner *windows.SID) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("verify private staging DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("verify private staging DACL: %w", err)
	}
	flags, _, err := sd.Control()
	if err != nil {
		return err
	}
	if dacl == nil || flags&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("filesystem did not protect the staging DACL")
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	stageAccess, childAccess := false, false
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("filesystem changed the private staging DACL")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.Equals(owner) {
			stageAccess = stageAccess || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE == 0
			childAccess = childAccess || ace.Header.AceFlags&windows.OBJECT_INHERIT_ACE != 0
		} else if !sid.Equals(system) {
			return errors.New("filesystem granted unexpected access to the staging directory")
		}
	}
	if !stageAccess || !childAccess {
		return errors.New("staging DACL does not grant the download owner access to the directory and its files")
	}
	return nil
}

func ordinaryWindowsFileSecurity(dir string, info windows.SECURITY_INFORMATION) (*windows.SECURITY_DESCRIPTOR, error) {
	for {
		name, err := windowsPublicationName(filepath.Join(dir, ".rdtui-security-"+rand.Text()))
		if err != nil {
			return nil, err
		}
		// No contents are ever written. DELETE_ON_CLOSE prevents a probe
		// from being left behind on an error or after process termination.
		file, err := windows.CreateFile(name, windows.READ_CONTROL|windows.DELETE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.CREATE_NEW, windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sd, err := windows.GetSecurityInfo(file, windows.SE_FILE_OBJECT, info)
		return sd, errors.Join(err, windows.CloseHandle(file))
	}
}

func publishFile(ctx context.Context, staged, final string, replace bool) error {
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
	var sd *windows.SECURITY_DESCRIPTOR
	var moveFlags uint32
	if replace {
		old, err := openPublicationFile(to, windows.READ_CONTROL)
		switch {
		case err == nil:
			sd, err = windows.GetSecurityInfo(old, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
			if err = errors.Join(err, windows.CloseHandle(old)); err != nil {
				return fmt.Errorf("read destination DACL: %w", err)
			}
			moveFlags = windows.MOVEFILE_REPLACE_EXISTING
		case !errors.Is(err, os.ErrNotExist):
			return err
		}
		// If absent, don't clobber a file which appears after the check.
	}
	if sd == nil {
		sd, err = ordinaryWindowsFileSecurity(filepath.Dir(final), windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			return fmt.Errorf("read inherited destination DACL: %w", err)
		}
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read destination DACL: %w", err)
	}

	// Snapshot the destination's effective DACL before committing the name.
	// Protect the snapshot so it cannot pick up private staging ACEs.
	err = windows.SetNamedSecurityInfo(staged, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
	if err != nil {
		return fmt.Errorf("apply destination DACL: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Only the same-volume rename changes the destination. Unlike
	// ReplaceFileW, this has no partially completed backup/merge steps.
	return windows.MoveFileEx(from, to, moveFlags)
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
