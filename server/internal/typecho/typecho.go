// Package typecho verifies credentials against a Typecho blog's user table.
//
// # WHY THIS EXISTS
//
// Typecho has no OIDC provider, so "log in to Readest with the same account as
// the blog" cannot be done by federating protocols. The alternative is to read
// the blog's own user table and verify its password hash — which is what this
// package does.
//
// The coupling is deliberately narrow and switchable:
//
//   - Typecho is only ever a CREDENTIAL SOURCE. A successful check yields an
//     email, and the account it resolves to is still a normal row in this
//     server's own `users` table. Nothing downstream knows Typecho exists.
//   - `AUTH_SOURCE` selects the mode: `local` (default) never touches Typecho.
//     Setting it to `typecho` enables the extra login path; flipping it back
//     disables the path without losing any account, because the Readest account
//     and its data keep existing independently.
//   - The blog's database is opened READ-ONLY, and only `typecho_users` is read.
//
// The password algorithm is PHPass "portable" hashes ($P$), which Typecho uses.
package typecho

import (
	"crypto/md5"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

// User is the part of a blog account this server needs.
type User struct {
	UID     int64
	Name    string
	Email   string
	Screen  string
	Group   string
	Created int64
}

// itoa64 is PHPass's base64 alphabet. It is NOT the standard one: the digits
// follow the letters' case order, and the loop in encode64 consumes three bytes
// per four characters.
const itoa64 = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// VerifyPortableHash checks a password against a PHPass $P$ hash.
//
// PHPass is iterated MD5 over a salted password, with the salt and the final
// digest encoded in that custom base64. Reimplemented here rather than pulled in
// as a dependency: the algorithm is 40 lines and a supply-chain dependency for a
// password check is a poor trade.
func VerifyPortableHash(password, stored string) bool {
	// $P$<log2 rounds><8-char salt><22-char digest>
	if len(stored) != 34 || !strings.HasPrefix(stored, "$P$") {
		return false
	}
	countLog2 := strings.IndexByte(itoa64, stored[3])
	if countLog2 < 7 || countLog2 > 30 {
		return false
	}
	salt := stored[4:12]

	// Iterated MD5: hash the password once with the salt, then re-hash the digest
	// with the password each round.
	sum := md5.Sum([]byte(salt + password))
	count := 1 << uint(countLog2)
	for i := 0; i < count; i++ {
		h := md5.New()
		h.Write(sum[:])
		h.Write([]byte(password))
		copy(sum[:], h.Sum(nil))
	}
	encoded := encode64(sum[:], 16)
	// Constant-time: a timing oracle on a password check is a real attack.
	return subtle.ConstantTimeCompare([]byte(encoded), []byte(stored[12:])) == 1
}

// encode64 is PHPass's custom base64 over `count` bytes.
func encode64(in []byte, count int) string {
	var sb strings.Builder
	sb.Grow(24)
	i := 0
	for i < count {
		value := uint(in[i])
		i++
		sb.WriteByte(itoa64[value&0x3f])
		if i < count {
			value |= uint(in[i]) << 8
		}
		sb.WriteByte(itoa64[(value>>6)&0x3f])
		if i >= count {
			break
		}
		i++
		if i < count {
			value |= uint(in[i]) << 16
		}
		sb.WriteByte(itoa64[(value>>12)&0x3f])
		if i >= count {
			break
		}
		i++
		sb.WriteByte(itoa64[(value>>18)&0x3f])
	}
	return sb.String()
}

// Store reads accounts from a Typecho database.
type Store struct {
	db *sql.DB
	// prefix is the blog's table prefix (usually "typecho_").
	prefix string
}

// NewStore wraps an already-open handle. The caller is responsible for opening
// it read-only.
func NewStore(db *sql.DB, prefix string) *Store {
	if prefix == "" {
		prefix = "typecho_"
	}
	if !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}
	return &Store{db: db, prefix: prefix}
}

// Close releases the handle.
func (s *Store) Close() error { return s.db.Close() }

// Ping reports whether the blog database is reachable, so the login path can
// fail fast instead of hanging.
func (s *Store) Ping() error { return s.db.Ping() }

// FindByEmail returns the account with this address, or nil.
func (s *Store) FindByEmail(email string) (*User, error) {
	return s.find(`SELECT uid,name,mail,screenName,"group",created FROM `+
		s.prefix+`users WHERE LOWER(mail)=?`, strings.ToLower(strings.TrimSpace(email)))
}

// FindByName returns the account with this login name, or nil.
func (s *Store) FindByName(name string) (*User, error) {
	return s.find(`SELECT uid,name,mail,screenName,"group",created FROM `+
		s.prefix+`users WHERE name=?`, strings.TrimSpace(name))
}

func (s *Store) find(query string, arg interface{}) (*User, error) {
	var u User
	var mail, screen, group sql.NullString
	var created sql.NullInt64
	err := s.db.QueryRow(query, arg).
		Scan(&u.UID, &u.Name, &mail, &screen, &group, &created)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query typecho user: %w", err)
	}
	u.Email = strings.ToLower(strings.TrimSpace(mail.String))
	u.Screen = screen.String
	u.Group = group.String
	u.Created = created.Int64
	return &u, nil
}

// PasswordHash returns the stored hash for one account. It is read in a separate
// query so the hash never travels with the profile fields a caller might log.
func (s *Store) PasswordHash(uid int64) (string, error) {
	var pw sql.NullString
	err := s.db.QueryRow(`SELECT password FROM `+s.prefix+`users WHERE uid=?`, uid).Scan(&pw)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query typecho password: %w", err)
	}
	return pw.String, nil
}

// Authenticate verifies an identifier (email or login name) and password.
//
// It returns the account on success, and (nil, nil) when the credentials are
// wrong — an error is reserved for the database being unavailable, so the caller
// can tell "wrong password" from "the blog is down".
func (s *Store) Authenticate(identifier, password string) (*User, error) {
	if strings.TrimSpace(identifier) == "" || password == "" {
		return nil, nil
	}
	u, err := s.FindByEmail(identifier)
	if err != nil {
		return nil, err
	}
	if u == nil {
		u, err = s.FindByName(identifier)
		if err != nil {
			return nil, err
		}
	}
	if u == nil {
		return nil, nil
	}
	hash, err := s.PasswordHash(u.UID)
	if err != nil {
		return nil, err
	}
	if hash == "" || !VerifyPortableHash(password, hash) {
		return nil, nil
	}
	return u, nil
}

// DisplayName is the nickname to carry into Readest: the blog's screen name,
// falling back to the login name. Truncated to what the profile header can show.
func (u *User) DisplayName() string {
	name := strings.TrimSpace(u.Screen)
	if name == "" {
		name = strings.TrimSpace(u.Name)
	}
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > 64 {
		r := []rune(name)
		name = string(r[:64])
	}
	return name
}

// DefaultAvatarBase is the Gravatar-compatible host the blog itself uses by
// default (see __TYPECHO_GRAVATAR_PREFIX__ in its config).
const DefaultAvatarBase = "https://cn.cravatar.com/avatar/"

// AvatarURL returns the blog's avatar for this user.
//
// Typecho stores no avatar column: the picture is Gravatar's, keyed by the MD5 of
// the account's address. Reproducing that derivation is what makes the Readest
// profile show the same face as the blog.
//
// The size suffix (`?s=`) is ignored by Gravatar when the path already carries
// `-L`, so the plain URL is used and the client scales it.
func (u *User) AvatarURL(base string) string {
	email := strings.ToLower(strings.TrimSpace(u.Email))
	if email == "" {
		return ""
	}
	if base == "" {
		base = DefaultAvatarBase
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	sum := md5.Sum([]byte(email))
	return base + hex.EncodeToString(sum[:]) + "?d=mp&s=256"
}

// stub for the linter: encoding/base64 is otherwise unused here.
var _ = base64.StdEncoding
