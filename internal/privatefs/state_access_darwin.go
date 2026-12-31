package privatefs

import (
	"encoding/binary"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Darwin ACLs can grant write access independently of Unix mode bits. Permit
// the non-inheriting "deny delete" ACL macOS uses on Application Support for
// the parent only; private state itself may not have an ACL.
func aclAllowed(f *os.File, allowDenyDelete bool) bool {
	const returnedAttrs = 0x80000000    // ATTR_CMN_RETURNED_ATTRS
	const extendedSecurity = 0x00400000 // ATTR_CMN_EXTENDED_SECURITY
	attrs := struct {                   // struct attrlist from <sys/attr.h>
		count, reserved                       uint16
		common, volume, directory, file, fork uint32
	}{count: 5, common: returnedAttrs | extendedSecurity}
	// Length, attribute_set_t, attrreference_t, then a kauth_filesec header
	// and one kauth_ace. Larger ACLs cannot match the single permitted entry.
	const aclReference = 24
	const filesecOffset = aclReference + 8
	const filesecHeaderSize = 44
	const aceSize = 24
	var buf [filesecOffset + filesecHeaderSize + aceSize]byte
	const reportFullSize = 4 // FSOPT_REPORT_FULLSIZE
	_, _, errno := syscall.Syscall6(syscall.SYS_FGETATTRLIST, f.Fd(),
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf)), uintptr(len(buf)), reportFullSize, 0)
	runtime.KeepAlive(f)
	size := binary.NativeEndian.Uint32(buf[0:4])
	common := binary.NativeEndian.Uint32(buf[4:8])
	if errno != 0 || size < aclReference {
		return false
	}
	if common == returnedAttrs {
		return true
	}
	if !allowDenyDelete || common != returnedAttrs|extendedSecurity || size != uint32(len(buf)) ||
		binary.NativeEndian.Uint32(buf[aclReference:]) != filesecOffset-aclReference ||
		binary.NativeEndian.Uint32(buf[aclReference+4:]) != filesecHeaderSize+aceSize {
		return false
	}
	const filesecMagic = 0x012cc16d // KAUTH_FILESEC_MAGIC
	const deny = 2                  // KAUTH_ACE_DENY, with no inheritance flags
	const deleteRight = 1 << 4      // KAUTH_VNODE_DELETE
	filesec := buf[filesecOffset:]
	ace := filesec[filesecHeaderSize:]
	return binary.NativeEndian.Uint32(filesec) == filesecMagic &&
		binary.NativeEndian.Uint32(filesec[36:]) == 1 && // acl_entrycount
		binary.NativeEndian.Uint32(filesec[40:]) == 0 && // acl_flags
		binary.NativeEndian.Uint32(ace[16:]) == deny && // ace_flags after UUID
		binary.NativeEndian.Uint32(ace[20:]) == deleteRight
}
