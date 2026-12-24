// Package wechat implements strictly read-only discovery, snapshotting,
// pure-Go SQLCipher 4 decryption and schema-aware reading of macOS WeChat 4.x
// databases.
package wechat

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Verified macOS WeChat 4.x SQLCipher 4 raw-key layout parameters.
const (
	PageSize    = 4096
	SaltSize    = 16
	IVSize      = 16
	HMACSize    = 64
	ReserveSize = IVSize + HMACSize // 80
	UsableSize  = PageSize - ReserveSize
	RawKeySize  = 32
)

// SQLiteMagic is the 16-byte plaintext SQLite database header prefix.
var SQLiteMagic = []byte("SQLite format 3\x00")

var (
	// ErrInvalidKey indicates the supplied key is not a 32-byte raw key / 64 hex chars.
	ErrInvalidKey = errors.New("wechat: invalid database key (expected 64 hex chars / 32 bytes)")
	// ErrTruncatedDB indicates the database is smaller than a single SQLCipher page.
	ErrTruncatedDB = errors.New("wechat: database is smaller than one SQLCipher page")
	// ErrPageSize indicates the database file size is not page aligned (mid-write snapshot).
	ErrPageSize = errors.New("wechat: database size is not page aligned (possibly mid-write)")
	// ErrPage1MAC indicates page 1 failed HMAC authentication.
	ErrPage1MAC = errors.New("wechat: page 1 HMAC verification failed (wrong key or mid-write snapshot)")
	// ErrPage1Header indicates page 1 decrypted but failed SQLite header sanity checks.
	ErrPage1Header = errors.New("wechat: page 1 decrypted header failed SQLite sanity check")
	// ErrPageMAC indicates an authenticated page failed HMAC verification.
	ErrPageMAC = errors.New("wechat: page HMAC verification failed")
)

// PageMACError identifies the failing page number without exposing key material.
type PageMACError struct {
	Page uint32
}

func (e *PageMACError) Error() string {
	return fmt.Sprintf("wechat: page %d HMAC verification failed", e.Page)
}

// Unwrap allows errors.Is(err, ErrPageMAC).
func (e *PageMACError) Unwrap() error { return ErrPageMAC }

// ParseRawKey decodes a 64-char hex raw key (optionally x'...'-wrapped,
// 0x-prefixed or quoted).
func ParseRawKey(keyHex string) ([]byte, error) {
	s := strings.TrimSpace(keyHex)
	if len(s) >= 3 && (s[0] == 'x' || s[0] == 'X') && (s[1] == '\'' || s[1] == '"') && s[len(s)-1] == s[1] {
		s = s[2 : len(s)-1]
	}
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "'\"")
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
	}
	if len(s) != RawKeySize*2 {
		return nil, ErrInvalidKey
	}
	key, err := hex.DecodeString(s)
	if err != nil || len(key) != RawKeySize {
		return nil, ErrInvalidKey
	}
	return key, nil
}

// NormalizeKeyHex validates a key and returns lowercase 64-char hex.
func NormalizeKeyHex(keyHex string) (string, error) {
	key, err := ParseRawKey(keyHex)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(key), nil
}

// DeriveMacKey computes SQLCipher 4's raw-key MAC key:
// macSalt = salt XOR 0x3a; macKey = PBKDF2-HMAC-SHA512(rawKey, macSalt, 2, 32).
func DeriveMacKey(rawKey, salt []byte) ([]byte, error) {
	if len(rawKey) != RawKeySize {
		return nil, ErrInvalidKey
	}
	if len(salt) < SaltSize {
		return nil, errors.New("wechat: salt shorter than 16 bytes")
	}
	var macSalt [SaltSize]byte
	for i := 0; i < SaltSize; i++ {
		macSalt[i] = salt[i] ^ 0x3a
	}
	macKey, err := pbkdf2.Key(sha512.New, string(rawKey), macSalt[:], 2, 32)
	if err != nil {
		return nil, fmt.Errorf("wechat: derive mac key: %w", err)
	}
	return macKey, nil
}

// DeriveKeyFromPassphrase derives a SQLCipher 4 raw 32-byte key from a
// 32-byte master passphrase candidate using PBKDF2-HMAC-SHA512.
func DeriveKeyFromPassphrase(passphrase []byte, salt []byte, iter int) ([]byte, error) {
	if iter <= 0 {
		return nil, errors.New("wechat: PBKDF2 iteration count must be positive")
	}
	if len(salt) < SaltSize {
		return nil, errors.New("wechat: salt shorter than 16 bytes")
	}
	if len(passphrase) == 0 {
		return nil, ErrInvalidKey
	}
	key, err := pbkdf2.Key(sha512.New, string(passphrase), salt, iter, RawKeySize)
	if err != nil {
		return nil, fmt.Errorf("wechat: derive key from passphrase: %w", err)
	}
	return key, nil
}

// ResolveKeyForPage1 validates a 64-hex key against page 1. A raw key that
// verifies directly is accepted first; otherwise the candidate is treated as a
// master passphrase and PBKDF2-HMAC-SHA512 is tried with the WeChat 4.2.x
// iteration counts (256000 then 64000). The returned method is one of "raw",
// "pbkdf2_256000" or "pbkdf2_64000".
func ResolveKeyForPage1(keyHex string, page1 []byte) (rawKey []byte, method string, err error) {
	candidate, err := ParseRawKey(keyHex)
	if err != nil {
		return nil, "", err
	}
	if len(page1) < PageSize {
		return nil, "", ErrPage1MAC
	}
	if VerifyPage1(candidate, page1) {
		return candidate, "raw", nil
	}
	salt := page1[:SaltSize]
	for _, tc := range []struct {
		iter   int
		method string
	}{
		{256000, "pbkdf2_256000"},
		{64000, "pbkdf2_64000"},
	} {
		derived, derr := DeriveKeyFromPassphrase(candidate, salt, tc.iter)
		if derr != nil {
			return nil, "", derr
		}
		if VerifyPage1(derived, page1) {
			return derived, tc.method, nil
		}
	}
	return nil, "", ErrPage1MAC
}

// ResolveKeyFile verifies keyHex against the first page of dbPath read-only,
// applying raw-key and master-passphrase derivation via ResolveKeyForPage1.
func ResolveKeyFile(keyHex, dbPath string) (rawKey []byte, method string, err error) {
	f, err := os.Open(dbPath)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	page1 := make([]byte, PageSize)
	if _, err := io.ReadFull(f, page1); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, "", ErrPage1MAC
		}
		return nil, "", err
	}
	return ResolveKeyForPage1(keyHex, page1)
}

func validSQLitePageSize(n int) bool {
	switch n {
	case 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536:
		return true
	}
	return false
}

func page1HeaderSanity(plain4000 []byte) bool {
	if len(plain4000) < 4 {
		return false
	}
	pageSize := int(binary.BigEndian.Uint16(plain4000[0:2]))
	if !validSQLitePageSize(pageSize) {
		return false
	}
	writeVer, readVer := plain4000[2], plain4000[3]
	return (writeVer == 1 || writeVer == 2) && (readVer == 1 || readVer == 2)
}

// VerifyPage1 validates a SQLCipher 4 raw key against a 4096-byte page 1 via
// constant-time HMAC-SHA512 comparison and SQLite header sanity checks.
func VerifyPage1(rawKey, page1 []byte) bool {
	if len(rawKey) != RawKeySize || len(page1) < PageSize {
		return false
	}
	macKey, err := DeriveMacKey(rawKey, page1[:SaltSize])
	if err != nil {
		return false
	}
	mac := hmac.New(sha512.New, macKey)
	var pgno [4]byte
	binary.LittleEndian.PutUint32(pgno[:], 1)
	mac.Write(page1[SaltSize : UsableSize+IVSize]) // page1[16:4032] = ciphertext + IV
	mac.Write(pgno[:])
	expected := mac.Sum(nil)
	if !hmac.Equal(expected, page1[UsableSize+IVSize:PageSize]) {
		return false
	}
	// Sanity-check the decrypted header tail (bytes 16..19 of the SQLite header).
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		return false
	}
	iv := page1[UsableSize : UsableSize+IVSize]
	plain := make([]byte, UsableSize-SaltSize) // 4000 bytes
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, page1[SaltSize:UsableSize])
	return page1HeaderSanity(plain)
}

// VerifyKeyHexPage1 is a convenience wrapper around VerifyPage1.
func VerifyKeyHexPage1(keyHex string, page1 []byte) bool {
	key, err := ParseRawKey(keyHex)
	if err != nil {
		return false
	}
	return VerifyPage1(key, page1)
}

// VerifyKeyFile verifies keyHex against the first page of dbPath (read-only).
func VerifyKeyFile(keyHex, dbPath string) (bool, error) {
	key, err := ParseRawKey(keyHex)
	if err != nil {
		return false, err
	}
	f, err := os.Open(dbPath)
	if err != nil {
		return false, err
	}
	defer f.Close()
	page1 := make([]byte, PageSize)
	if _, err := io.ReadFull(f, page1); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	return VerifyPage1(key, page1), nil
}

// DecryptFileOptions tunes DecryptFile.
type DecryptFileOptions struct {
	// Workers caps the page-decryption worker pool; 0 uses runtime.NumCPU().
	Workers int
}

// DecryptStats summarizes a DecryptFile operation.
type DecryptStats struct {
	Pages     int64         `json:"pages"`
	Bytes     int64         `json:"bytes"`
	Elapsed   time.Duration `json:"-"`
	ElapsedMS int64         `json:"elapsed_ms"`
	Workers   int           `json:"workers"`
}

type decryptJob struct {
	firstPage uint32 // 1-based
	pages     int
}

// DecryptFile decrypts a SQLCipher 4 raw-key database from srcPath into
// dstPath using a bounded worker pool. The destination is written atomically
// (0600 temp file + rename) and removed on failure. It never mutates the
// source: srcPath is opened read-only.
func DecryptFile(ctx context.Context, srcPath, dstPath string, rawKey []byte, opts ...DecryptFileOptions) (DecryptStats, error) {
	var o DecryptFileOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	stats := DecryptStats{}
	err := decryptFileTo(ctx, srcPath, dstPath, rawKey, o, &stats)
	return stats, err
}

func decryptFileTo(ctx context.Context, srcPath, dstPath string, rawKey []byte, o DecryptFileOptions, stats *DecryptStats) error {
	t0 := time.Now()
	if len(rawKey) != RawKeySize {
		return ErrInvalidKey
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("wechat: open encrypted db: %w", err)
	}
	defer src.Close()

	info, err := src.Stat()
	if err != nil {
		return fmt.Errorf("wechat: stat encrypted db: %w", err)
	}
	if info.Size() < PageSize {
		return ErrTruncatedDB
	}
	if info.Size()%PageSize != 0 {
		return ErrPageSize
	}
	totalPages := info.Size() / PageSize

	// Fast fail on page 1 before spinning up the pool.
	page1 := make([]byte, PageSize)
	if _, err := io.ReadFull(io.NewSectionReader(src, 0, PageSize), page1); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncatedDB
		}
		return fmt.Errorf("wechat: read page 1: %w", err)
	}
	if !VerifyPage1(rawKey, page1) {
		// Distinguish bad header from bad MAC by re-checking MAC only.
		if !verifyPage1MAC(rawKey, page1) {
			return ErrPage1MAC
		}
		return ErrPage1Header
	}
	macKey, err := DeriveMacKey(rawKey, page1[:SaltSize])
	if err != nil {
		return err
	}

	workers := o.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	if workers > int(totalPages) {
		workers = int(totalPages)
	}
	if workers < 1 {
		workers = 1
	}

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return fmt.Errorf("wechat: create plaintext dir: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".tmp-*")
	if err != nil {
		return fmt.Errorf("wechat: create temp plaintext: %w", err)
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("wechat: chmod temp plaintext: %w", err)
	}
	if err := tmp.Truncate(info.Size()); err != nil {
		return fmt.Errorf("wechat: size temp plaintext: %w", err)
	}

	const chunkPages = 64
	ctx2, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan decryptJob)
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	fail := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					fail(errors.New("wechat: page decrypt worker panic recovered"))
				}
			}()
			block, err := aes.NewCipher(rawKey)
			if err != nil {
				fail(err)
				return
			}
			mac := hmac.New(sha512.New, macKey)
			rawBuf := make([]byte, chunkPages*PageSize)
			outBuf := make([]byte, chunkPages*PageSize)
			macBuf := make([]byte, UsableSize+IVSize+4) // page ciphertext + IV + LE pgno
			sumBuf := make([]byte, 0, HMACSize)

			for job := range jobs {
				if ctx2.Err() != nil {
					return
				}
				raw := rawBuf[:job.pages*PageSize]
				off := int64(job.firstPage-1) * PageSize
				if _, err := src.ReadAt(raw, off); err != nil {
					fail(fmt.Errorf("wechat: read pages %d..%d: %w", job.firstPage, job.firstPage+uint32(job.pages)-1, err))
					return
				}
				out := outBuf[:job.pages*PageSize]
				for i := 0; i < job.pages; i++ {
					if i%16 == 0 && ctx2.Err() != nil {
						return
					}
					page := raw[i*PageSize : (i+1)*PageSize]
					pgno := job.firstPage + uint32(i)
					dst := out[i*PageSize : (i+1)*PageSize]
					mac.Reset()
					if pgno == 1 {
						// HMAC covers page1[16:4032] (ciphertext + IV) and LE page number 1.
						copy(macBuf, page[SaltSize:UsableSize+IVSize])
						binary.LittleEndian.PutUint32(macBuf[UsableSize:], 1)
						mac.Write(macBuf[:UsableSize+4])
						sum := mac.Sum(sumBuf[:0])
						if !hmac.Equal(sum, page[UsableSize+IVSize:PageSize]) {
							fail(&PageMACError{Page: 1})
							return
						}
						iv := page[UsableSize : UsableSize+IVSize]
						cipher.NewCBCDecrypter(block, iv).CryptBlocks(dst[SaltSize:UsableSize], page[SaltSize:UsableSize])
						copy(dst[:SaltSize], SQLiteMagic)
						clear(dst[UsableSize:])
						continue
					}
					// HMAC covers page[0:4032] (ciphertext + IV) and LE page number.
					copy(macBuf, page[:UsableSize+IVSize])
					binary.LittleEndian.PutUint32(macBuf[UsableSize+IVSize:], pgno)
					mac.Write(macBuf[:UsableSize+IVSize+4])
					sum := mac.Sum(sumBuf[:0])
					if !hmac.Equal(sum, page[UsableSize+IVSize:PageSize]) {
						fail(&PageMACError{Page: pgno})
						return
					}
					iv := page[UsableSize : UsableSize+IVSize]
					cipher.NewCBCDecrypter(block, iv).CryptBlocks(dst[:UsableSize], page[:UsableSize])
					clear(dst[UsableSize:])
				}
				if _, err := tmp.WriteAt(out, off); err != nil {
					fail(fmt.Errorf("wechat: write plaintext pages %d..%d: %w", job.firstPage, job.firstPage+uint32(job.pages)-1, err))
					return
				}
			}
		}()
	}

produce:
	for first := uint32(1); first <= uint32(totalPages); first += chunkPages {
		n := chunkPages
		if rem := int(uint64(totalPages) - uint64(first) + 1); rem < n {
			n = rem
		}
		select {
		case <-ctx2.Done():
			break produce
		case jobs <- decryptJob{firstPage: first, pages: n}:
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("wechat: close temp plaintext: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("wechat: chmod temp plaintext: %w", err)
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return fmt.Errorf("wechat: install plaintext db: %w", err)
	}
	_ = os.Chmod(dstPath, 0o600)
	cleanupTmp = false
	stats.Pages = totalPages
	stats.Bytes = info.Size()
	stats.Elapsed = time.Since(t0)
	stats.ElapsedMS = stats.Elapsed.Milliseconds()
	stats.Workers = workers
	return nil
}

func verifyPage1MAC(rawKey, page1 []byte) bool {
	if len(rawKey) != RawKeySize || len(page1) < PageSize {
		return false
	}
	macKey, err := DeriveMacKey(rawKey, page1[:SaltSize])
	if err != nil {
		return false
	}
	mac := hmac.New(sha512.New, macKey)
	var pgno [4]byte
	binary.LittleEndian.PutUint32(pgno[:], 1)
	mac.Write(page1[SaltSize : UsableSize+IVSize])
	mac.Write(pgno[:])
	return hmac.Equal(mac.Sum(nil), page1[UsableSize+IVSize:PageSize])
}

// decryptPageWithBlock authenticates and decrypts one 4096-byte SQLCipher page.
// It is used for WAL frames (the hot path uses an inlined worker-loop variant).
func decryptPageWithBlock(block cipher.Block, macKey, page []byte, pgno uint32) ([]byte, error) {
	if len(page) < PageSize || pgno == 0 {
		return nil, ErrTruncatedDB
	}
	mac := hmac.New(sha512.New, macKey)
	var pgnoLE [4]byte
	binary.LittleEndian.PutUint32(pgnoLE[:], pgno)
	out := make([]byte, PageSize)
	if pgno == 1 {
		mac.Write(page[SaltSize : UsableSize+IVSize])
		mac.Write(pgnoLE[:])
		if !hmac.Equal(mac.Sum(nil), page[UsableSize+IVSize:PageSize]) {
			return nil, &PageMACError{Page: 1}
		}
		iv := page[UsableSize : UsableSize+IVSize]
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(out[SaltSize:UsableSize], page[SaltSize:UsableSize])
		copy(out[:SaltSize], SQLiteMagic)
		if !page1HeaderSanity(out[SaltSize:UsableSize]) {
			return nil, ErrPage1Header
		}
		return out, nil
	}
	mac.Write(page[:UsableSize+IVSize])
	mac.Write(pgnoLE[:])
	if !hmac.Equal(mac.Sum(nil), page[UsableSize+IVSize:PageSize]) {
		return nil, &PageMACError{Page: pgno}
	}
	iv := page[UsableSize : UsableSize+IVSize]
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out[:UsableSize], page[:UsableSize])
	return out, nil
}
