package aivault

import (
	"bytes"
	"golang.org/x/sys/windows"
	"unsafe"
)

func (v *Vault) protect(data []byte, encrypt bool) ([]byte, error) {
	scope := []byte(v.id)
	entropy := windows.DataBlob{Size: uint32(len(scope)), Data: &scope[0]}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, ErrVault
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return bytes.Clone(unsafe.Slice(out.Data, out.Size)), nil
}
