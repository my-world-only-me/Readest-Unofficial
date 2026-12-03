//go:build ignore

package main

import "golang.org/x/crypto/scrypt"

// scryptForKey derives the XOR mask exactly as rust-minisign does.
//
// rust-minisign does NOT feed opslimit/memlimit to scrypt directly: it runs them
// through raw_scrypt_params (helpers.rs), which converts them into (log2(N), r, p).
// For the minisign defaults — opslimit 1048576, memlimit 33554432 — the branch
// taken is the memlimit one, giving log2(N)=15, r=8, p=1, i.e. N=32768.
//
// Using N=opslimit instead produces a valid scrypt key that simply is not the one
// minisign derived, so the checksum fails and tauri reports "Wrong password".
func scryptForKey(password string, salt []byte, opsLimit, memLimit uint64, outLen int) ([]byte, error) {
	const r = 8

	if opsLimit < memLimit/32 {
		// Memory is not the constraint.
		maxN := opsLimit / (r * 4)
		nLog2 := uint8(1)
		for nLog2 < 63 {
			if uint64(1)<<nLog2 > maxN/2 {
				break
			}
			nLog2++
		}
		return scrypt.Key([]byte(password), salt, 1<<nLog2, r, 1, outLen)
	}

	maxN := memLimit / (r * 128)
	nLog2 := uint8(1)
	for nLog2 < 63 {
		if uint64(1)<<nLog2 > maxN/2 {
			break
		}
		nLog2++
	}
	maxRP := (opsLimit / 4) / (uint64(1) << nLog2)
	if maxRP > 0x3fffffff {
		maxRP = 0x3fffffff
	}
	p := uint32(1)
	if maxRP/uint64(r) > 0 {
		p = uint32(maxRP / uint64(r))
	}
	return scrypt.Key([]byte(password), salt, 1<<nLog2, r, int(p), outLen)
}
