//go:build ignore

// verifysignkey round-trips a generated keypair through the same decoding the
// Tauri updater does, and proves a signature made with the secret key verifies
// against the public key.
//
//	go run verifysignkey.go <private-key-file> <password>
//
// This exists because "the file looks right" is not evidence. If the kdf block,
// the salt placement or the box layout is off by a byte, the updater rejects every
// future release and the only symptom is a failed update on a user's machine.
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/nacl/secretbox"
	"golang.org/x/crypto/scrypt"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: verifysignkey <private-key-file> <password>")
		os.Exit(2)
	}
	privPath := os.Args[1]
	password := ""
	if len(os.Args) > 2 {
		password = os.Args[2]
	}

	raw, err := os.ReadFile(privPath + ".pub")
	if err != nil {
		fmt.Println("read pub:", err)
		os.Exit(1)
	}
	pubPayload, err := decodeMinisign(string(raw))
	if err != nil {
		fmt.Println("decode pub:", err)
		os.Exit(1)
	}

	rawPriv, err := os.ReadFile(privPath)
	if err != nil {
		fmt.Println("read priv:", err)
		os.Exit(1)
	}
	privPayload, err := decodeMinisign(string(rawPriv))
	if err != nil {
		fmt.Println("decode priv:", err)
		os.Exit(1)
	}

	// --- public key: Ed | 8-byte key id | 32-byte key ---------------------
	if len(pubPayload) != 2+8+32 {
		fmt.Printf("pub payload length = %d, want 42\n", len(pubPayload))
		os.Exit(1)
	}
	if string(pubPayload[0:2]) != "Ed" {
		fmt.Printf("pub magic = %q, want Ed\n", string(pubPayload[0:2]))
		os.Exit(1)
	}
	pubKeyID := pubPayload[2:10]
	pubKey := pubPayload[10:]

	// --- secret key: Ed | ops(8) | mem(8) | alg(4) | keyid(8) | salt(32) | box
	if string(privPayload[0:2]) != "Ed" {
		fmt.Printf("priv magic = %q, want Ed\n", string(privPayload[0:2]))
		os.Exit(1)
	}
	ops := le64(privPayload[2:10])
	mem := le64(privPayload[10:18])
	alg := le32(privPayload[18:22])
	privKeyID := privPayload[22:30]
	salt := privPayload[30:62]
	boxed := privPayload[62:]

	if string(pubKeyID) != string(privKeyID) {
		fmt.Println("key id mismatch between public and secret key")
		os.Exit(1)
	}
	fmt.Printf("key id match: %X\n", privKeyID)
	fmt.Printf("kdf: ops=%d mem=%d alg=%d\n", ops, mem, alg)

	var key [32]byte
	if ops == 0 {
		// Unencrypted: all-zero key.
	} else {
		derived, err := scrypt.Key([]byte(password), salt, int(ops), 8, 1, 32)
		if err != nil {
			fmt.Println("scrypt:", err)
			os.Exit(1)
		}
		copy(key[:], derived)
	}

	var nonce [24]byte
	seed, ok := secretbox.Open(nil, boxed, &nonce, &key)
	if !ok {
		fmt.Println("FAIL: could not open the secret key box (wrong password or bad layout)")
		os.Exit(1)
	}
	if len(seed) != 32 {
		fmt.Printf("seed length = %d, want 32\n", len(seed))
		os.Exit(1)
	}

	priv := ed25519.NewKeyFromSeed(seed)
	derivedPub := priv.Public().(ed25519.PublicKey)
	if !equal(derivedPub, pubKey) {
		fmt.Println("FAIL: the secret key does not derive the published public key")
		os.Exit(1)
	}
	fmt.Println("secret key derives the published public key: yes")

	// --- sign and verify, which is what the updater actually does ----------
	msg := []byte("readest-unlocked update verification probe")
	sig := ed25519.Sign(priv, msg)
	if !ed25519.Verify(ed25519.PublicKey(pubKey), msg, sig) {
		fmt.Println("FAIL: signature does not verify")
		os.Exit(1)
	}
	fmt.Println("signature verifies against the public key: yes")
	fmt.Println("\nOK — this keypair is consistent and usable.")
}

// decodeMinisign returns the base64 payload of a minisign file, skipping its
// untrusted-comment line.
func decodeMinisign(text string) ([]byte, error) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "untrusted comment:") {
			continue
		}
		return base64.StdEncoding.DecodeString(line)
	}
	return nil, fmt.Errorf("no base64 payload found")
}

func le64(b []byte) uint64 {
	var v uint64
	for i := 7; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}

func le32(b []byte) uint32 {
	var v uint32
	for i := 3; i >= 0; i-- {
		v = v<<8 | uint32(b[i])
	}
	return v
}

func equal(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
