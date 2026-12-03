//go:build ignore

// checkkey opens a minisign secret key exactly as rust-minisign does, and proves
// the result signs and verifies.
//
//	go run checkkey.go <key-file> [password]
//
// rust-minisign's into_secret_key:
//
//	opslimit = load_u64_le(kdf_opslimit_le)
//	memlimit = load_u64_le(kdf_memlimit_le)
//	params   = raw_scrypt_params(memlimit, opslimit, 20)
//	stream   = scrypt(password, salt, params, CHK_BYTES + SECRETKEY_BYTES + KEYNUM_BYTES)
//	keynum ^= stream[0..8];  sk ^= stream[8..72];  chk ^= stream[72..104]
//
// A wrong mask still "decrypts" into plausible bytes, so the only trustworthy
// check is the checksum: blake2b-256 over sig_alg | keynum | sk must match chk.
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/blake2b"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: checkkey <key-file> [password]")
		os.Exit(2)
	}
	path := os.Args[1]
	password := ""
	if len(os.Args) > 2 {
		password = os.Args[2]
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Println("read:", err)
		os.Exit(1)
	}
	var body string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "untrusted comment:") {
			continue
		}
		body = line
		break
	}
	d, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		fmt.Println("base64:", err)
		os.Exit(1)
	}
	if len(d) != 158 {
		fmt.Printf("length %d, want 158\n", len(d))
		os.Exit(1)
	}

	fmt.Printf("sig_alg=%q kdf_alg=%q chk_alg=%q\n",
		string(d[0:2]), string(d[2:4]), string(d[4:6]))

	salt := d[6:38]
	ops := le64(d[38:46])
	mem := le64(d[46:54])
	fmt.Printf("ops=%d mem=%d\n", ops, mem)

	body2 := make([]byte, len(d)-54)
	copy(body2, d[54:])

	if ops != 0 {
		// Same conversion rust-minisign's raw_scrypt_params performs; see
		// scryptForKey in gensignkey.go for the derivation and the reasoning.
		stream, err := scryptForKey(password, salt, ops, mem, len(body2))
		if err != nil {
			fmt.Println("scrypt:", err)
			os.Exit(1)
		}
		for i := range body2 {
			body2[i] ^= stream[i]
		}
	}

	keynum := body2[0:8]
	sk := body2[8:72]
	chk := body2[72:104]

	// 104-byte tail: 8 + 64 + 32.
	if len(body2) != 104 {
		fmt.Printf("masked region %d bytes, want 104\n", len(body2))
		os.Exit(1)
	}

	sum, err := blake2b.New256(nil)
	if err != nil {
		fmt.Println("blake2b:", err)
		os.Exit(1)
	}
	sum.Write([]byte("Ed"))
	sum.Write(keynum)
	sum.Write(sk)
	want := sum.Sum(nil)
	if base64.StdEncoding.EncodeToString(want) != base64.StdEncoding.EncodeToString(chk) {
		fmt.Printf("FAIL: checksum mismatch 閳?the password %q does not open this key\n", password)
		os.Exit(1)
	}
	fmt.Printf("password %q opens the key: yes (checksum verified)\n", password)

	priv := ed25519.NewKeyFromSeed(sk[0:32])
	derivedPub := priv.Public().(ed25519.PublicKey)
	if string(derivedPub) != string(sk[32:64]) {
		fmt.Println("FAIL: seed does not derive the embedded public key")
		os.Exit(1)
	}
	fmt.Println("seed derives the embedded public key: yes")

	msg := []byte("probe")
	sig := ed25519.Sign(priv, msg)
	if !ed25519.Verify(ed25519.PublicKey(sk[32:64]), msg, sig) {
		fmt.Println("FAIL: signature does not verify")
		os.Exit(1)
	}
	fmt.Println("signature verifies: yes")
	fmt.Printf("key id: %X\n", keynum)
}

func le64(b []byte) uint64 {
	var v uint64
	for i := 7; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}
