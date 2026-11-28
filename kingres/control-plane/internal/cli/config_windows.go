// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package cli

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func currentUserSID() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return u.User.Sid, nil
}

// protectConfigFile replaces the access list of the file by one that lets only the current user
// in, and stops it from inheriting any other entry from the folder (Windows has no file modes).
func protectConfigFile(f *os.File) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(f.Name(), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// checkConfigAccess refuses a config file whose access list lets in anyone but the current user,
// the system and the administrators (the entries a folder under %AppData% has).
func checkConfigAccess(path string, _ os.FileInfo) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return exitf(ExitFailure, "reading the access list of %s: %v", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return exitf(ExitFailure, "the config file %s has no access list, so everyone can read it; it holds a token: delete it and sign in again", path)
	}
	me, err := currentUserSID()
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	trusted := []*windows.SID{me}
	for _, s := range []string{"S-1-5-18", "S-1-5-32-544", "S-1-3-0"} { // system, administrators, creator owner
		if sid, err := windows.StringToSid(s); err == nil {
			trusted = append(trusted, sid)
		}
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return exitf(ExitFailure, "reading the access list of %s: %v", path, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)) //nolint:gosec // the SID follows the header in the entry
		ok := false
		for _, t := range trusted {
			ok = ok || sid.Equals(t)
		}
		if !ok {
			return exitf(ExitFailure, "the config file %s can be used by %s: it holds a token, so only you may have access (icacls %q /inheritance:r /grant:r %%USERNAME%%:F), or delete it and sign in again", path, sid.String(), path)
		}
	}
	return nil
}
