package session

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Password rules.
const (
	// MinPasswordLength is the shortest password accepted: NIST SP 800-63B
	// asks for 15 characters where the password alone signs in.
	// Config.MinPasswordLength can raise it, never lower it.
	MinPasswordLength = 15
	// MaxPasswordLength is the longest: long enough for any passphrase,
	// short enough to bound the work of hashing.
	MaxPasswordLength = 256
)

// params are the parameters of argon2id. They are stored with every hash,
// so that raising them later rehashes each password at its next sign-in.
type params struct {
	memory  uint32 // KiB
	time    uint32
	threads uint8
	keyLen  uint32
	saltLen int
}

// currentParams follow the recommendation of OWASP for argon2id: 19 MiB,
// two passes, one lane.
var currentParams = params{memory: 19 * 1024, time: 2, threads: 1, keyLen: 32, saltLen: 16}

// hasher hashes and verifies passwords, a bounded number at a time: each
// hash takes memory.memory KiB, and a burst of sign-ins must not take all
// the memory of the process.
type hasher struct {
	p     params
	slots chan struct{}
	dummy string // a hash of nothing: what an unknown user is verified against
}

func newHasher(p params) *hasher {
	h := &hasher{p: p, slots: make(chan struct{}, max(2, runtime.GOMAXPROCS(0)))}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // never fails
	salt := h.salt()
	h.dummy = encode(h.derive(secret, salt), salt, p)
	return h
}

func (h *hasher) salt() []byte {
	s := make([]byte, h.p.saltLen)
	_, _ = rand.Read(s) // never fails
	return s
}

func (h *hasher) derive(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, h.p.time, h.p.memory, h.p.threads, h.p.keyLen)
}

func (h *hasher) acquire(ctx context.Context) error {
	select {
	case h.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *hasher) release() { <-h.slots }

// hash returns the encoded hash of a password with the current parameters.
func (h *hasher) hash(ctx context.Context, password string) (string, error) {
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer h.release()
	salt := h.salt()
	return encode(h.derive([]byte(password), salt), salt, h.p), nil
}

// encode writes the PHC string format of argon2id:
// $argon2id$v=19$m=19456,t=2,p=1$<salt>$<key>.
func encode(key, salt []byte, p params) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.memory, p.time, p.threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// verify reports whether password matches the encoded hash, in constant
// time, and whether the hash was made with other parameters than the
// current ones — then it should be replaced. An empty encoded hash is
// verified against the dummy, so that it takes the same time and fails.
func (h *hasher) verify(ctx context.Context, password, encoded string) (ok, outdated bool, err error) {
	if encoded == "" {
		encoded = h.dummy
		defer func() { ok, outdated = false, false }()
	}
	p, salt, key, err := decode(encoded)
	if err != nil {
		return false, false, err
	}
	if err := h.acquire(ctx); err != nil {
		return false, false, err
	}
	defer h.release()
	got := argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, uint32(len(key)))
	ok = subtle.ConstantTimeCompare(got, key) == 1
	outdated = p.memory != h.p.memory || p.time != h.p.time || p.threads != h.p.threads || uint32(len(key)) != h.p.keyLen || len(salt) != h.p.saltLen
	return ok, outdated, nil
}

var errHash = errors.New("session: a stored password hash is not an argon2id hash this version can read")

func decode(encoded string) (params, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return params{}, nil, nil, errHash
	}
	var p params
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, _ := strings.Cut(kv, "=")
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return params{}, nil, nil, errHash
		}
		switch k {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.time = uint32(n)
		case "p":
			if n > 255 {
				return params{}, nil, nil, errHash
			}
			p.threads = uint8(n)
		}
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	key, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || p.memory == 0 || p.time == 0 || p.threads == 0 || len(key) == 0 {
		return params{}, nil, nil, errHash
	}
	return p, salt, key, nil
}

// checkPassword returns what is wrong with a new password, or "".
func checkPassword(password string, minLength int) string {
	n := utf8.RuneCountInString(password)
	switch {
	case !utf8.ValidString(password):
		return "must be valid UTF-8"
	case n < minLength:
		return fmt.Sprintf("must be at least %d characters long", minLength)
	case n > MaxPasswordLength:
		return fmt.Sprintf("must be at most %d characters long", MaxPasswordLength)
	}
	return ""
}

// generatePassword returns a random password of 24 characters from an
// alphabet without look-alikes: about 139 bits.
func generatePassword() string {
	const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	out := make([]byte, 24)
	for i := range out {
		out[i] = alphabet[randIndex(len(alphabet))]
	}
	return string(out)
}

// randIndex is a uniform random number in [0, n).
func randIndex(n int) int {
	limit := 256 - 256%n
	var b [1]byte
	for {
		_, _ = rand.Read(b[:])
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}
