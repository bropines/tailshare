// SPDX-License-Identifier: BSD-3-Clause
package profileacl

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func Private(f *os.File, st os.FileInfo) bool {
	defer runtime.KeepAlive(f)
	handle := windows.Handle(f.Fd())
	var file windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(handle, &file) != nil || file.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (!st.IsDir() && file.NumberOfLinks != 1) {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return false
	}
	for idx := range uint32(acl.AceCount) {
		var grant *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, idx, &grant) != nil || grant.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		principal := (*windows.SID)(unsafe.Pointer(&grant.SidStart))
		if !principal.Equals(owner) && !principal.IsWellKnown(windows.WinBuiltinAdministratorsSid) && !principal.IsWellKnown(windows.WinLocalSystemSid) {
			return false
		}
	}
	return true
}
