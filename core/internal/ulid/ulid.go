// Package ulid implements lexicographically sortable, 128-bit ULIDs
// (48-bit millisecond timestamp + 80-bit monotonic randomness) encoded as
// 26-character Crockford Base32 strings.
package ulid

import (
	"crypto/rand"
	"errors"
	"sync"
	"time"
)

const (
	// EncodedSize is the canonical ULID string length.
	EncodedSize = 26
	alphabet    = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

// ErrInvalid is returned when a string is not a canonical ULID.
var ErrInvalid = errors.New("ulid: invalid ULID string")

var (
	mu       sync.Mutex
	lastMS   uint64
	lastRand [10]byte // 80 bits, big-endian
)

// New generates a new monotonic ULID for the current time.
func New() string {
	id, err := NewE()
	if err != nil {
		// crypto/rand failing is unrecoverable for unique task IDs; panic so we
		// never silently emit collisions.
		panic(err)
	}
	return id
}

// NewAt generates a ULID for the supplied timestamp using fresh randomness.
// It does not participate in the monotonic state used by New.
func NewAt(t time.Time) string {
	ms := uint64(t.UnixMilli())
	if ms < 0 {
		ms = 0
	}
	var r [10]byte
	if _, err := rand.Read(r[:]); err != nil {
		panic(err)
	}
	return encode(ms, r)
}

// NewE is like New but returns an error if the OS random source fails.
func NewE() (string, error) {
	ms := uint64(time.Now().UnixMilli())
	mu.Lock()
	defer mu.Unlock()

	if ms <= lastMS {
		// Clock stalled or moved backwards: stay monotonic within the process.
		ms = lastMS
		for i := len(lastRand) - 1; i >= 0; i-- {
			lastRand[i]++
			if lastRand[i] != 0 {
				break
			}
		}
	} else {
		lastMS = ms
		if _, err := rand.Read(lastRand[:]); err != nil {
			return "", err
		}
	}
	return encode(ms, lastRand), nil
}

func encode(ms uint64, rnd [10]byte) string {
	var raw [16]byte
	raw[0] = byte(ms >> 40)
	raw[1] = byte(ms >> 32)
	raw[2] = byte(ms >> 24)
	raw[3] = byte(ms >> 16)
	raw[4] = byte(ms >> 8)
	raw[5] = byte(ms)
	copy(raw[6:], rnd[:])

	var out [EncodedSize]byte
	// 128 raw bits are preceded by two zero padding bits to fill 26*5=130 bits.
	for i := 0; i < EncodedSize; i++ {
		start := i*5 - 2
		var v byte
		for j := 0; j < 5; j++ {
			pos := start + j
			v <<= 1
			if pos >= 0 && pos < 128 {
				v |= (raw[pos/8] >> uint(7-pos%8)) & 1
			}
		}
		out[i] = alphabet[v]
	}
	return string(out[:])
}

// Valid reports whether s is a structurally valid canonical ULID.
func Valid(s string) bool {
	if len(s) != EncodedSize {
		return false
	}
	if s[0] > '7' { // timestamp top bits must fit 48 bits
		return false
	}
	for i := 0; i < len(s); i++ {
		if decodeChar(s[i]) < 0 {
			return false
		}
	}
	return true
}

// ParseTime extracts the embedded millisecond timestamp.
func ParseTime(s string) (time.Time, error) {
	if !Valid(s) {
		return time.Time{}, ErrInvalid
	}
	var ms uint64
	for i := 0; i < 10; i++ {
		ms = (ms << 5) | uint64(decodeChar(s[i]))
	}
	return time.UnixMilli(int64(ms)).UTC(), nil
}

const upperAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func decodeChar(c byte) int {
	for i := 0; i < len(upperAlphabet); i++ {
		if upperAlphabet[i] == c {
			return i
		}
	}
	return -1
}
