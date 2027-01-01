//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestKeyStoreRoundTrip(t *testing.T) {
	ks := &keyStore{path: filepath.Join(t.TempDir(), "key.dat")}
	if _, err := ks.load(); !errors.Is(err, errNoKey) {
		t.Fatalf("empty store: %v", err)
	}
	if ks.has() {
		t.Fatal("has() true before save")
	}

	secret := "sk-юnittest-fake-key-\U0001F419"
	if err := ks.save(secret); err != nil {
		t.Fatalf("save: %v", err)
	}
	if !ks.has() {
		t.Fatal("has() false after save")
	}

	// On-disk blob must NOT contain the plaintext.
	blob, _ := os.ReadFile(ks.path)
	if len(blob) == 0 {
		t.Fatal("empty blob written")
	}
	if string(blob) == secret || len(blob) < len(secret) {
		t.Fatal("plaintext written to disk")
	}
	// Rough check: DPAPI blob differs from input.
	if string(blob[:4]) == "sk-u" {
		t.Fatal("looks like plaintext")
	}

	got, err := ks.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got != secret {
		t.Fatalf("roundtrip: got %q", got)
	}

	// Overwrite with a new key.
	if err := ks.save("other-key"); err != nil {
		t.Fatalf("re-save: %v", err)
	}
	if got, _ := ks.load(); got != "other-key" {
		t.Fatalf("replace: got %q", got)
	}

	if err := ks.remove(); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := ks.load(); !errors.Is(err, errNoKey) {
		t.Fatalf("after remove: %v", err)
	}
}

func TestKeyStoreCorrupt(t *testing.T) {
	ks := &keyStore{path: filepath.Join(t.TempDir(), "key.dat")}
	if err := os.WriteFile(ks.path, []byte("not-a-dpapi-blob-xxxxxxxxxxxxxxxx"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ks.load(); err == nil {
		t.Fatal("corrupt blob loaded")
	}
}
