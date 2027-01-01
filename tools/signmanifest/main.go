// Command signmanifest creates an offline Ed25519 seed or signs exact manifest bytes.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

func main() {
	generate := flag.Bool("generate", false, "create a private seed and a .pub file")
	key := flag.String("key", "", "private seed file")
	pub := flag.String("public", "", "expected public key (hex or base64)")
	manifest := flag.String("manifest", "dist/manifest.json", "input manifest")
	output := flag.String("out", "dist/manifest.sig", "output signature")
	flag.Parse()
	if err := run(*generate, *key, *pub, *manifest, *output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func exclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func run(generate bool, key, pub, manifest, out string) error {
	if key == "" {
		return errors.New("-key required")
	}
	if generate {
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		if err = exclusive(key, private.Seed()); err != nil {
			return err
		}
		return exclusive(key+".pub", []byte(hex.EncodeToString(public)))
	}
	seed, err := os.ReadFile(key)
	if err != nil {
		return err
	}
	if len(seed) != ed25519.SeedSize {
		return errors.New("expected a 32-byte Ed25519 seed")
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	signature := ed25519.Sign(ed25519.NewKeyFromSeed(seed), raw)
	expected, err := hex.DecodeString(pub)
	if err != nil || len(expected) != ed25519.PublicKeySize {
		expected, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(pub, "="))
	}
	if err != nil || len(expected) != ed25519.PublicKeySize || !ed25519.Verify(expected, raw, signature) {
		return errors.New("signature does not match release public key")
	}
	return exclusive(out, signature)
}
