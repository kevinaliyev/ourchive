//go:build windows

package hosthealth

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileIDOf returns "<volume serial>:<file index>" for an open file: the NTFS file ID, which a
// move or rename on the same volume keeps.
func fileIDOf(f *os.File) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return "", err
	}
	idx := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	return fmt.Sprintf("%08x:%016x", info.VolumeSerialNumber, idx), nil
}

// GetFinalPathNameByHandle flags (FILE_NAME_NORMALIZED, VOLUME_NAME_DOS).
const (
	fileNameNormalized = 0x0
	volumeNameDOS      = 0x0
)

var procOpenFileByID = windows.NewLazySystemDLL("kernel32.dll").NewProc("OpenFileById")

// fileIDDescriptor is FILE_ID_DESCRIPTOR with Type = FileIdType (a 64-bit LARGE_INTEGER ID). The
// union is 16 bytes, so the struct is 24.
type fileIDDescriptor struct {
	Size   uint32
	Type   uint32
	FileID int64
	_      [8]byte
}

// findFileByID returns where the file with id (from fileIDOf) is now, opening it by ID on the
// volume that holds hint. No folder is scanned. It fails on volumes without the lookup (network
// shares, FAT), and on a different volume.
func findFileByID(hint, id string) (string, error) {
	vol, idx, ok := strings.Cut(id, ":")
	if !ok {
		return "", errors.New("not a Windows file ID")
	}
	n, err := strconv.ParseUint(idx, 16, 64)
	if err != nil {
		return "", err
	}
	hintHandle, err := openForQuery(hint)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(hintHandle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(hintHandle, &info); err != nil {
		return "", err
	}
	if fmt.Sprintf("%08x", info.VolumeSerialNumber) != vol {
		return "", errors.New("the file was on another volume")
	}
	if err := procOpenFileByID.Find(); err != nil {
		return "", err
	}
	desc := fileIDDescriptor{Size: uint32(unsafe.Sizeof(fileIDDescriptor{})), Type: 0, FileID: int64(n)}
	r, _, callErr := procOpenFileByID.Call(
		uintptr(hintHandle),
		uintptr(unsafe.Pointer(&desc)),
		uintptr(windows.FILE_READ_ATTRIBUTES),
		uintptr(windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE),
		0,
		uintptr(windows.FILE_FLAG_BACKUP_SEMANTICS),
	)
	h := windows.Handle(r)
	if h == windows.InvalidHandle {
		if callErr == nil || callErr == windows.ERROR_SUCCESS {
			callErr = errors.New("OpenFileById failed")
		}
		return "", callErr
	}
	defer windows.CloseHandle(h)
	return finalPathOf(h)
}

// resolvedPath is path as the volume itself names it (subst drives and junctions resolved), so it
// compares with what findFileByID returns.
func resolvedPath(path string) (string, error) {
	h, err := openForQuery(path)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	return finalPathOf(h)
}

func openForQuery(path string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

func finalPathOf(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), fileNameNormalized|volumeNameDOS)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return stripLongPrefix(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, n+1)
	}
}

// stripLongPrefix turns \\?\C:\x into C:\x and \\?\UNC\srv\share into \\srv\share.
func stripLongPrefix(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\UNC\`):
		return `\\` + p[len(`\\?\UNC\`):]
	case strings.HasPrefix(p, `\\?\`):
		return p[len(`\\?\`):]
	}
	return p
}

// MovedLookupSupported reports whether this OS can find a moved file by its ID.
const MovedLookupSupported = true
