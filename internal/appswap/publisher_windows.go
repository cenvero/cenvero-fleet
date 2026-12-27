// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appswap

import (
	"crypto/x509"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ours are the files in the app's folder that hold code of this project; the
// others belong to .NET and Windows.
var ours = []string{program, "FleetApp.dll", "Fleet.Core.dll", "fleet-setup.exe"}

// samePublisher checks that an app that a publisher has signed is only replaced
// by one that the same has signed. One without a signature may be replaced by
// any: the two signatures of the archive have been checked in any case.
func samePublisher(app, next string) error {
	want, err := publisher(filepath.Join(app, program))
	if err != nil {
		return fmt.Errorf("read who signed the app: %w", err)
	}
	if want == "" {
		return nil
	}
	for _, name := range ours {
		file := filepath.Join(next, name)
		got, err := publisher(file)
		if err != nil {
			return fmt.Errorf("read who signed %s of the update: %w", name, err)
		}
		if got != want {
			return fmt.Errorf("%s of the update is signed by %q, not by %q", name, got, want)
		}
		if err := trusted(file); err != nil {
			return fmt.Errorf("the code signature of %s of the update is not valid: %w", name, err)
		}
	}
	return nil
}

var (
	crypt32          = windows.NewLazySystemDLL("crypt32.dll")
	cryptMsgGetParam = crypt32.NewProc("CryptMsgGetParam")
	cryptMsgClose    = crypt32.NewProc("CryptMsgClose")
)

const (
	encodings      = windows.X509_ASN_ENCODING | windows.PKCS_7_ASN_ENCODING
	signerCertInfo = 7 // CMSG_SIGNER_CERT_INFO_PARAM
)

// publisher is who signed file, or "" when nobody did. Certificates are renewed
// often, so it is the name in them that counts, not the certificate.
func publisher(file string) (string, error) {
	path, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return "", err
	}
	var store, message windows.Handle
	err = windows.CryptQueryObject(windows.CERT_QUERY_OBJECT_FILE, unsafe.Pointer(path), windows.CERT_QUERY_CONTENT_FLAG_PKCS7_SIGNED_EMBED, // #nosec G103 -- the Windows API
		windows.CERT_QUERY_FORMAT_FLAG_BINARY, 0, nil, nil, nil, &store, &message, nil)
	if errors.Is(err, windows.Errno(windows.CRYPT_E_NO_MATCH)) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer windows.CertCloseStore(store, 0)     //nolint:errcheck // nothing to do about it
	defer cryptMsgClose.Call(uintptr(message)) //nolint:errcheck // nothing to do about it

	var size uint32
	if ok, _, err := cryptMsgGetParam.Call(uintptr(message), signerCertInfo, 0, 0, uintptr(unsafe.Pointer(&size))); ok == 0 { // #nosec G103 -- the Windows API
		return "", err
	}
	info := make([]uint64, size/8+1)                                                                                                                          // aligned for the structure in it
	if ok, _, err := cryptMsgGetParam.Call(uintptr(message), signerCertInfo, 0, uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(&size))); ok == 0 { // #nosec G103 -- the Windows API
		return "", err
	}
	found, err := windows.CertFindCertificateInStore(store, encodings, 0, windows.CERT_FIND_SUBJECT_CERT, unsafe.Pointer(&info[0]), nil) // #nosec G103 -- the Windows API
	if err != nil {
		return "", err
	}
	defer windows.CertFreeCertificateContext(found)                                          //nolint:errcheck // nothing to do about it
	certificate, err := x509.ParseCertificate(unsafe.Slice(found.EncodedCert, found.Length)) // #nosec G103 -- the Windows API
	if err != nil {
		return "", err
	}
	who := certificate.Subject
	name := strings.Join(append(append([]string{who.CommonName}, who.Organization...), who.Country...), ", ")
	if who.CommonName == "" {
		return "", errors.New("the certificate names nobody")
	}
	return name, nil
}

// trusted checks that file is as it was signed, with a certificate that Windows
// accepts for programs.
func trusted(file string) error {
	path, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	info := windows.WinTrustFileInfo{FilePath: path}
	info.Size = uint32(unsafe.Sizeof(info))
	data := windows.WinTrustData{
		UIChoice:                        windows.WTD_UI_NONE,
		RevocationChecks:                windows.WTD_REVOKE_NONE, // it has to work without a network
		UnionChoice:                     windows.WTD_CHOICE_FILE,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&info), // #nosec G103 -- the Windows API
		StateAction:                     windows.WTD_STATEACTION_VERIFY,
	}
	data.Size = uint32(unsafe.Sizeof(data))
	verified := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	return errors.Join(verified, windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data))
}
