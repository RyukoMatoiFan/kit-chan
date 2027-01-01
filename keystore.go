//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"
)

// keyStore persists the DeepSeek API key as a DPAPI blob. Protection
// scope is the current Windows user (no CRYPTPROTECT_LOCAL_MACHINE), so
// the blob can only be decrypted by the same account.
type keyStore struct {
	path string
}

var errNoKey = errors.New("no API key stored")

// defaultKeyStore stores the blob under %LocalAppData%\Kit-chan.
// KITCHAN_STORE overrides the path (used by tests/self-test).
func defaultKeyStore() *keyStore {
	if p := os.Getenv("KITCHAN_STORE"); p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		return &keyStore{path: p}
	}
	dir := appDataDir()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return &keyStore{path: filepath.Join(dir, "key.dat")}
}

func (ks *keyStore) has() bool {
	st, err := os.Stat(ks.path)
	return err == nil && st.Size() > 0
}

// protect runs CryptProtectData (current user) on plaintext.
func protect(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("cannot protect empty key")
	}
	in := dataBlob{CbData: uint32(len(plain)), PbData: &plain[0]}
	var out dataBlob
	r, _, e := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0,
		uintptr(cryptProtectUIForbidden),
		uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return nil, fmt.Errorf("CryptProtectData failed: %w", e)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.PbData)))
	buf := make([]byte, out.CbData)
	copy(buf, unsafe.Slice(out.PbData, out.CbData))
	return buf, nil
}

// unprotect runs CryptUnprotectData (current user) on blob.
func unprotect(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errNoKey
	}
	in := dataBlob{CbData: uint32(len(blob)), PbData: &blob[0]}
	var out dataBlob
	r, _, e := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0,
		uintptr(cryptProtectUIForbidden),
		uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return nil, fmt.Errorf("CryptUnprotectData failed: %w", e)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.PbData)))
	buf := make([]byte, out.CbData)
	copy(buf, unsafe.Slice(out.PbData, out.CbData))
	return buf, nil
}

// save stores key as a DPAPI blob. An empty key removes the blob.
// The plaintext is zeroed before returning.
func (ks *keyStore) save(key string) error {
	if key == "" {
		return ks.remove()
	}
	plain := []byte(key)
	defer func() {
		for i := range plain {
			plain[i] = 0
		}
	}()
	blob, err := protect(plain)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(ks.path), 0o755); err != nil {
		return err
	}
	tmp := ks.path + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, ks.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// load returns the decrypted key.
func (ks *keyStore) load() (string, error) {
	blob, err := os.ReadFile(ks.path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errNoKey
		}
		return "", err
	}
	if len(blob) == 0 {
		return "", errNoKey
	}
	plain, err := unprotect(blob)
	if err != nil {
		return "", err
	}
	defer func() {
		for i := range plain {
			plain[i] = 0
		}
	}()
	return string(plain), nil
}

func (ks *keyStore) remove() error {
	err := os.Remove(ks.path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
