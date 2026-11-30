package protectedfs

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func protected(path string, info os.FileInfo, private bool) bool {
	if info == nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return false
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	handle, err := windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	file := os.NewFile(uintptr(handle), path)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	var attrs windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(handle, &attrs) != nil || attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	trusted := func(sid *windows.SID) bool {
		return sid != nil && (sid.Equals(user.User.Sid) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid))
	}
	owner, _, err := sd.Owner()
	if err != nil || !trusted(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	const fileDeleteChild = 0x0040 // FILE_DELETE_CHILD from WinNT.h
	forbidden := windows.ACCESS_MASK(windows.GENERIC_WRITE | windows.GENERIC_ALL | windows.WRITE_DAC | windows.WRITE_OWNER | windows.DELETE |
		windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | fileDeleteChild)
	if private {
		forbidden |= windows.GENERIC_READ | windows.GENERIC_EXECUTE | windows.FILE_READ_DATA | windows.FILE_READ_EA | windows.FILE_EXECUTE
	}
	for i := uint16(0); i < acl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, uint32(i), &ace) != nil {
			return false
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			// SidStart is the first DWORD of the inline SID in this Windows ABI.
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if ace.Mask&forbidden != 0 && !trusted(sid) {
				// A creator-owner placeholder applies only to future children.
				if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE == 0 || !sid.IsWellKnown(windows.WinCreatorOwnerSid) {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

// Move on the same volume with write-through. Omitting REPLACE_EXISTING keeps
// the first publisher's record, including when two processes race.
func install(temp, target string) error {
	from, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "publish", Old: temp, New: target, Err: err}
	}
	return nil
}

func claimDirectory(parent, path string) error {
	temp, err := os.MkdirTemp(parent, ".claim-")
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	return install(temp, path)
}

// SyncParent is already covered by the write-through move on Windows.
func SyncParent(string) error { return nil }
