package debug

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openPlatformLog(dir string) (*os.File, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)")
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	for {
		path := filepath.Join(dir, "debug-"+rand.Text()+".log")
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return nil, err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE,
			&sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		final := filepath.Join(dir, "debug.log")
		if err := os.Rename(path, final); err != nil {
			// A reader without FILE_SHARE_DELETE can keep the previous log in
			// place. Continue on our private handle, not on that old file.
			_, _ = fmt.Fprintf(os.Stderr, "debug: keeping session log at %s: %v\n", path, err)
			return os.NewFile(uintptr(handle), path), nil
		}
		return os.NewFile(uintptr(handle), final), nil
	}
}
