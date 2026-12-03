//go:build ignore

// gensignkey generates a keypair in rust-minisign's exact format, which is what
// `tauri signer generate` writes.
//
//	go run gensignkey.go <outfile>
//
// SECRET KEY LAYOUT (198 bytes, base64'd onto one line)
//
//	offset size field
//	  0     2  sig_alg  "Ed"
//	  2     2  kdf_alg  "Sc" (scrypt) | 00 00 (unencrypted)
//	  4     2  chk_alg  "B2"
//	  6    32  kdf_salt
//	 38     8  kdf_opslimit   u64 LE
//	 46     8  kdf_memlimit   u64 LE
//	 54     8  keynum (key id), XORed
//	 62    64  secret key (seed||pubkey), XORed
//	126    32  blake2b-256 checksum, XORed
//
// The XOR mask is one 104-byte scrypt stream, consumed in that order 鈥?NOT a
// secretbox. Getting the length or the cipher wrong is silent here and fatal in
// tauri-cli, which reports "Wrong password for that key" even when the password
// is right, because the mask simply does not match.
package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/blake2b"
)

const (
	// minisign's defaults, from constants.rs.
	opsLimit = 1048576
	memLimit = 33554432

	chkBytes   = 32
	secretBts  = 64
	keynumBts  = 8
	kdfSaltBts = 32

	// The XOR stream covers keynum (8) + secret key (64) + checksum (32).
	streamBytes = keynumBts + secretBts + chkBytes

	// 2+2+2+32 + 8+8 + 8 + 64 + 32 = 198
	totalLen = 54 + keynumBts + secretBts + chkBytes
)

func main() {
	out := "readest-unlocked.key"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}

	password, err := readPassword()
	if err != nil {
		fatal(err)
	}
	if len(password) > 1024 {
		fatal(fmt.Errorf("password longer than 1024 bytes"))
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		fatal(err)
	}
	seed := priv.Seed()
	keyID := deriveKeyID(pub)

	// --- public key file --------------------------------------------------
	pubPayload := append(append([]byte("Ed"), keyID...), pub...)
	pubComment := "untrusted comment: minisign public key: " + strings.ToUpper(hexString(keyID))
	if err := os.WriteFile(out+".pub",
		[]byte(pubComment+"\n"+base64.StdEncoding.EncodeToString(pubPayload)+"\n"), 0o600); err != nil {
		fatal(err)
	}

	// --- secret key file --------------------------------------------------
	salt := make([]byte, kdfSaltBts)
	if _, err := rand.Read(salt); err != nil {
		fatal(err)
	}

	encrypted := password != ""
	buf := make([]byte, 0, totalLen)
	buf = append(buf, "Ed"...)
	if encrypted {
		buf = append(buf, "Sc"...)
	} else {
		buf = append(buf, 0, 0)
	}
	buf = append(buf, "B2"...)
	buf = append(buf, salt...)

	ops, mem := uint64(opsLimit), uint64(memLimit)
	if !encrypted {
		ops, mem = 0, 0
	}
	buf = binary.LittleEndian.AppendUint64(buf, ops)
	buf = binary.LittleEndian.AppendUint64(buf, mem)

	// keynum | sk | checksum, then XORed with the scrypt stream in place.
	keynum := make([]byte, keynumBts)
	copy(keynum, keyID)

	sk := make([]byte, secretBts)
	copy(sk[0:32], seed)
	copy(sk[32:64], pub)

	checksum := blake2b256(append(append([]byte("Ed"), keynum...), sk...))

	buf = append(buf, keynum...)
	buf = append(buf, sk...)
	buf = append(buf, checksum...)

	if len(buf) != totalLen {
		fatal(fmt.Errorf("built %d bytes, layout is %d", len(buf), totalLen))
	}

	if encrypted {
		stream, err := scryptForKey(password, salt, opsLimit, memLimit, streamBytes)
		if err != nil {
			fatal(err)
		}
		// keynum (8) | sk (64) | chk (32), masked in that order.
		body := buf[54:]
		for i := 0; i < len(body); i++ {
			body[i] ^= stream[i]
		}
	}

	secretComment := "untrusted comment: minisign encrypted secret key"
	if err := os.WriteFile(out,
		[]byte(secretComment+"\n"+base64.StdEncoding.EncodeToString(buf)+"\n"), 0o600); err != nil {
		fatal(err)
	}

	// --- what to paste into GitHub ----------------------------------------
	fileText := secretComment + "\n" + base64.StdEncoding.EncodeToString(buf) + "\n"
	fmt.Println()
	fmt.Printf("Wrote %s (%d bytes) and %s.pub\n", out, len(buf), out)
	fmt.Println()
	fmt.Println("READEST_UNLOCKED_UPDATER_PUBKEY (repository VARIABLE) =")
	fmt.Println(base64.StdEncoding.EncodeToString(pubPayload))
	fmt.Println()
	fmt.Println("TAURI_SIGNING_PRIVATE_KEY (repository SECRET) =")
	fmt.Println("  (base64 of the WHOLE key file 鈥?tauri decodes this and parses minisign text)")
	fmt.Println(base64.StdEncoding.EncodeToString([]byte(fileText)))
	fmt.Println()
	if !encrypted {
		fmt.Println("!! No password: leave TAURI_SIGNING_PRIVATE_KEY_PASSWORD empty.")
	}
	fmt.Println("Keep the .key file private. Do not commit it.")
}

// deriveKeyID is the first 8 bytes of blake2b-256 over the public key.
func deriveKeyID(pub []byte) []byte {
	return blake2b256(pub)[:8]
}

func blake2b256(b []byte) []byte {
	h, err := blake2b.New256(nil)
	if err != nil {
		fatal(err)
	}
	h.Write(b)
	return h.Sum(nil)
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = digits[v>>4]
		out[i*2+1] = digits[v&0x0f]
	}
	return string(out)
}

func readPassword() (string, error) {
	fmt.Print("Password for the secret key (empty for none): ")
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
