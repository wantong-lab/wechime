package wechat

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MaxImageDatBytes bounds a single encrypted WeChat .dat image file read from
// disk. Larger files are rejected before loading into memory.
const MaxImageDatBytes = 8 * 1024 * 1024

// Image encryption scheme labels returned by DecryptDatBytes.
const (
	ImageEncryptionPlaintext = "plaintext"
	ImageEncryptionV1        = "v1"
	ImageEncryptionV2        = "v2"
	ImageEncryptionXOR       = "xor"
)

// WeChat 4.x .dat image file signatures.
var (
	SIG_V1 = []byte{0x07, 0x08, 'V', '1', 0x08, 0x07}
	SIG_V2 = []byte{0x07, 0x08, 'V', '2', 0x08, 0x07}
)

// Typed image lookup/decryption errors. They never include filesystem paths or
// key material.
var (
	ErrImageKeyRequired       = errors.New("wechat: image AES key is required for V2 image")
	ErrInvalidImageKey        = errors.New("wechat: image AES key did not verify")
	ErrInvalidImageID         = errors.New("wechat: image id must be 32 hex characters")
	ErrImageTooLarge          = errors.New("wechat: image file exceeds size limit")
	ErrImageNotFound          = errors.New("wechat: image file not found")
	ErrImageDecryptFailed     = errors.New("wechat: image could not be decoded")
	ErrImageUnsupportedFormat = errors.New("wechat: unsupported image format (wxgf)")
)

var (
	// v1ImageAESKey is the fixed 16-byte ASCII key used by WeChat 4.x V1 .dat images.
	v1ImageAESKey = []byte("cfcd208495d565ef")

	imageIDRe      = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	imageIDMatchRe = regexp.MustCompile(`(?i)[0-9a-f]{32}`)
	xmlImageMD5Re  = regexp.MustCompile(`md5="([0-9a-fA-F]{32})"`)
	monthDirRe     = regexp.MustCompile(`^\d{4}-\d{2}$`)
	kvcommCodeRe   = regexp.MustCompile(`(?:^|_)(\d{5,15})_`)

	// imageDatSuffixes is the lookup preference order for one image ID.
	imageDatSuffixes = []string{"_h.dat", "_h_M.dat", ".dat", "_M.dat", "_b.dat", "_t.dat", "_t_M.dat"}
)

const (
	defaultImageXorKey     = byte(0xD5)
	imageLookupWalkLimit   = 5000
	verifyWalkEntryLimit   = 2000
	verifySampleLimit      = 3
	verifyKeySampleBytes   = 31 // 15-byte V2 header + first AES block
	defaultXorSampleLimit  = 200
	defaultXorWalkLimit    = 5000
	imageMonthDirScanLimit = 36
	autoImageKeyNegTTL     = 60 * time.Second
)

// DecodedImage is the result of decrypting one WeChat .dat image payload.
type DecodedImage struct {
	Data       []byte
	Format     string // jpg | png | webp | gif | bmp
	MIME       string // image/jpeg | image/png | image/webp | image/gif | image/bmp
	Encryption string // plaintext | v1 | v2 | xor
}

// IsValidImageID reports whether id is exactly 32 hexadecimal characters.
func IsValidImageID(id string) bool {
	return imageIDRe.MatchString(id)
}

// isJPEGHeader validates the JPEG SOI + marker prefix FF D8 FF [E0..EF|DB|C0|C2|FE].
func isJPEGHeader(data []byte) bool {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return false
	}
	m := data[3]
	return (m >= 0xE0 && m <= 0xEF) || m == 0xDB || m == 0xC0 || m == 0xC2 || m == 0xFE
}

// isWxgfPayload reports whether data is WeChat's proprietary wxgf
// (HEVC/AVIF) image container, which local preview cannot render.
func isWxgfPayload(data []byte) bool {
	return len(data) >= 4 && bytes.Equal(data[:4], []byte("wxgf"))
}

func detectImageFormat(data []byte) (format, mime string, ok bool) {
	switch {
	case isJPEGHeader(data):
		return "jpg", "image/jpeg", true
	case len(data) >= 4 && bytes.Equal(data[:4], []byte{0x89, 0x50, 0x4E, 0x47}):
		return "png", "image/png", true
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "webp", "image/webp", true
	case len(data) >= 4 && bytes.Equal(data[:4], []byte("GIF8")):
		return "gif", "image/gif", true
	case len(data) >= 2 && data[0] == 'B' && data[1] == 'M':
		return "bmp", "image/bmp", true
	default:
		return "", "", false
	}
}

// stripPKCS7 removes valid PKCS#7 padding (1..16 equal trailing bytes) and
// leaves malformed data unchanged.
func stripPKCS7(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > 16 || pad > len(data) {
		return data
	}
	for i := len(data) - pad; i < len(data); i++ {
		if data[i] != byte(pad) {
			return data
		}
	}
	return data[:len(data)-pad]
}

// DecryptDatBytes decodes one WeChat .dat image payload. It supports plaintext
// JPEG/PNG/WebP/GIF/BMP, WeChat 4.x V1/V2 container formats (AES-128-ECB +
// optional plaintext middle + XOR tail) and legacy single-byte XOR files.
// aesKey is required (first 16 bytes used) for V2 images; defaultXor seeds the
// XOR tail key when it cannot be fingerprinted from a JPEG EOI tail.
func DecryptDatBytes(data []byte, aesKey []byte, defaultXor byte) (*DecodedImage, error) {
	if format, mime, ok := detectImageFormat(data); ok {
		return &DecodedImage{
			Data:       data,
			Format:     format,
			MIME:       mime,
			Encryption: ImageEncryptionPlaintext,
		}, nil
	}
	if isWxgfPayload(data) {
		return nil, ErrImageUnsupportedFormat
	}
	if len(data) >= len(SIG_V2) && bytes.Equal(data[:len(SIG_V2)], SIG_V2) {
		return decryptWeChatContainer(data, aesKey, defaultXor, ImageEncryptionV2)
	}
	if len(data) >= len(SIG_V1) && bytes.Equal(data[:len(SIG_V1)], SIG_V1) {
		return decryptWeChatContainer(data, nil, defaultXor, ImageEncryptionV1)
	}
	return decryptLegacyXOR(data, defaultXor)
}

func decryptWeChatContainer(data []byte, aesKey []byte, defaultXor byte, encryption string) (*DecodedImage, error) {
	failErr := ErrInvalidImageKey
	if encryption == ImageEncryptionV1 {
		failErr = ErrImageDecryptFailed
	}
	if len(data) < 15 {
		return nil, failErr
	}
	var key16 []byte
	if encryption == ImageEncryptionV1 {
		key16 = v1ImageAESKey
	} else {
		if len(aesKey) < 16 {
			return nil, ErrImageKeyRequired
		}
		key16 = aesKey[:16]
	}
	aesSize := binary.LittleEndian.Uint32(data[6:10])
	xorSize := binary.LittleEndian.Uint32(data[10:14])
	payload := data[15:]
	if aesSize == 0 || uint64(aesSize) > uint64(len(payload)) || uint64(xorSize) > uint64(len(payload)) {
		return nil, failErr
	}
	aligned := uint64(aesSize) + (16 - uint64(aesSize%16))
	lengths := []uint64{aligned}
	if aesSize%16 == 0 {
		lengths = append(lengths, uint64(aesSize))
	}
	block, err := aes.NewCipher(key16)
	if err != nil {
		return nil, failErr
	}
	for _, aesLen64 := range lengths {
		if aesLen64 == 0 || aesLen64%16 != 0 || aesLen64 > uint64(len(payload)) {
			continue
		}
		aesLen := int(aesLen64)
		remainLen := len(payload) - aesLen
		if int(xorSize) > remainLen {
			continue
		}
		decAES := make([]byte, aesLen)
		for off := 0; off < aesLen; off += 16 {
			block.Decrypt(decAES[off:off+16], payload[off:off+16])
		}
		decAES = stripPKCS7(decAES)
		if isWxgfPayload(decAES) {
			return nil, ErrImageUnsupportedFormat
		}
		if _, _, ok := detectImageFormat(decAES); !ok {
			continue
		}
		rest := payload[aesLen:]
		rawLen := len(rest) - int(xorSize)
		if rawLen < 0 {
			continue
		}
		rawPart := rest[:rawLen]
		xorPart := rest[rawLen:]
		effXor := defaultXor
		if isJPEGHeader(decAES) && len(xorPart) >= 2 {
			n := len(xorPart)
			if xorPart[n-2]^effXor != 0xFF || xorPart[n-1]^effXor != 0xD9 {
				k0 := xorPart[n-2] ^ 0xFF
				k1 := xorPart[n-1] ^ 0xD9
				if k0 == k1 {
					effXor = k0
				}
			}
		}
		out := make([]byte, 0, len(decAES)+len(rawPart)+len(xorPart))
		out = append(out, decAES...)
		out = append(out, rawPart...)
		for _, b := range xorPart {
			out = append(out, b^effXor)
		}
		format, mime, ok := detectImageFormat(out)
		if !ok {
			continue
		}
		return &DecodedImage{
			Data:       out,
			Format:     format,
			MIME:       mime,
			Encryption: encryption,
		}, nil
	}
	return nil, failErr
}

func decryptLegacyXOR(data []byte, defaultXor byte) (*DecodedImage, error) {
	type xorMagic struct {
		prefix []byte
		format string
		mime   string
	}
	magics := []xorMagic{
		{[]byte{0xFF, 0xD8, 0xFF}, "jpg", "image/jpeg"},
		{[]byte{0x89, 0x50, 0x4E, 0x47}, "png", "image/png"},
		{[]byte{0x47, 0x49, 0x46, 0x38}, "gif", "image/gif"},
		{[]byte{0x52, 0x49, 0x46, 0x46}, "webp", "image/webp"},
	}
	if len(data) < 4 {
		return nil, ErrImageDecryptFailed
	}
	tryKey := func(k byte) (*DecodedImage, bool) {
		for _, m := range magics {
			if len(data) < len(m.prefix) {
				continue
			}
			match := true
			for i := range m.prefix {
				if data[i]^k != m.prefix[i] {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			out := make([]byte, len(data))
			for i, b := range data {
				out[i] = b ^ k
			}
			return &DecodedImage{
				Data:       out,
				Format:     m.format,
				MIME:       m.mime,
				Encryption: ImageEncryptionXOR,
			}, true
		}
		return nil, false
	}
	seen := map[byte]bool{}
	var candidates []byte
	add := func(k byte) {
		if seen[k] {
			return
		}
		seen[k] = true
		candidates = append(candidates, k)
	}
	for _, m := range magics {
		if len(data) >= len(m.prefix) {
			add(data[0] ^ m.prefix[0])
		}
	}
	add(defaultXor)
	for _, k := range candidates {
		if img, ok := tryKey(k); ok {
			return img, nil
		}
	}
	if k := data[0] ^ 'w'; data[1]^k == 'x' && data[2]^k == 'g' && data[3]^k == 'f' {
		return nil, ErrImageUnsupportedFormat
	}
	return nil, ErrImageDecryptFailed
}

// ExtractImageID returns the normalized 32-hex WeChat image file ID from one
// message. packed_info_data is preferred; XML md5="..." content is the fallback.
func ExtractImageID(packedInfo []byte, text string) string {
	if id := firstHex32(packedInfo); id != "" {
		return id
	}
	if m := xmlImageMD5Re.FindStringSubmatch(text); len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func firstHex32(data []byte) string {
	if len(data) < 32 {
		return ""
	}
	locs := imageIDMatchRe.FindAllIndex(data, -1)
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if start > 0 && isHexByte(data[start-1]) {
			continue
		}
		if end < len(data) && isHexByte(data[end]) {
			continue
		}
		return strings.ToLower(string(data[start:end]))
	}
	return ""
}

func monthKey(t time.Time) string {
	return t.Format("2006-01")
}

func firstOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
}

// imageCandidatesInDir returns every existing regular .dat candidate for
// baseID directly under dir in imageDatSuffixes preference order. Symlinks and
// non-regular entries are skipped; oversized files are tracked rather than
// aborting so a smaller sibling thumbnail (e.g. _t.dat) can still be tried.
// When no file is readable but at least one candidate exceeds MaxImageDatBytes,
// ErrImageTooLarge is returned.
func imageCandidatesInDir(dir, baseID string) ([]string, error) {
	cands := make([]string, 0, len(imageDatSuffixes))
	sawTooLarge := false
	for _, suffix := range imageDatSuffixes {
		p := filepath.Join(dir, baseID+suffix)
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		if fi.Size() > MaxImageDatBytes {
			sawTooLarge = true
			continue
		}
		cands = append(cands, p)
	}
	if len(cands) > 0 {
		return cands, nil
	}
	if sawTooLarge {
		return nil, ErrImageTooLarge
	}
	return nil, ErrImageNotFound
}

func findImageCandidatesInMonth(monthDir, baseID string) ([]string, error) {
	return imageCandidatesInDir(filepath.Join(monthDir, "Img"), baseID)
}

// LocateImageDatCandidates resolves all readable encrypted .dat candidates for
// one image ID under <accountDir>/msg/attach/<md5(talker)>/<YYYY-MM>/Img/, in
// imageDatSuffixes preference order (e.g. full-size .dat followed by _t.dat
// JPEG thumbnail siblings). It is strictly read-only.
//
// imageID must be 32 hex characters (otherwise ErrInvalidImageID). When
// talkerID is provided the lookup is O(1) around the timestamp month plus a
// bounded (<=36) month directory scan; when empty it falls back to a walk of
// the attach root capped at imageLookupWalkLimit visited entries.
func LocateImageDatCandidates(accountDir, talkerID, imageID string, ts int64) ([]string, error) {
	if !IsValidImageID(imageID) {
		return nil, ErrInvalidImageID
	}
	if strings.TrimSpace(accountDir) == "" {
		return nil, ErrImageNotFound
	}
	id := strings.ToLower(strings.TrimSpace(imageID))
	attachRoot := filepath.Join(accountDir, "msg", "attach")
	talkerID = strings.TrimSpace(talkerID)
	if talkerID != "" {
		talkerDir := filepath.Join(attachRoot, md5Hex(talkerID))
		checked := map[string]bool{}
		sawTooLarge := false
		tryMonth := func(m string) ([]string, bool) {
			if checked[m] {
				return nil, false
			}
			checked[m] = true
			cands, err := findImageCandidatesInMonth(filepath.Join(talkerDir, m), id)
			if err == nil {
				return cands, true
			}
			if errors.Is(err, ErrImageTooLarge) {
				sawTooLarge = true
			}
			return nil, false
		}
		if ts > 0 {
			t := time.Unix(ts, 0)
			first := firstOfMonth(t)
			for _, m := range []string{
				monthKey(t),
				monthKey(first.AddDate(0, -1, 0)),
				monthKey(first.AddDate(0, 1, 0)),
			} {
				if cands, ok := tryMonth(m); ok {
					return cands, nil
				}
			}
		}
		if entries, err := os.ReadDir(talkerDir); err == nil {
			months := make([]string, 0, len(entries))
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				name := ent.Name()
				if !monthDirRe.MatchString(name) || checked[name] {
					continue
				}
				months = append(months, name)
			}
			sort.Sort(sort.Reverse(sort.StringSlice(months)))
			if len(months) > imageMonthDirScanLimit {
				months = months[:imageMonthDirScanLimit]
			}
			for _, m := range months {
				if cands, ok := tryMonth(m); ok {
					return cands, nil
				}
			}
		}
		if sawTooLarge {
			return nil, ErrImageTooLarge
		}
		return nil, ErrImageNotFound
	}
	return locateImageCandidatesByWalk(attachRoot, id, imageLookupWalkLimit)
}

// LocateImageDat resolves the preferred (first) encrypted .dat file for one
// image ID. Prefer LocateImageDatCandidates when fallback siblings may exist.
func LocateImageDat(accountDir, talkerID, imageID string, ts int64) (string, error) {
	cands, err := LocateImageDatCandidates(accountDir, talkerID, imageID, ts)
	if err != nil {
		return "", err
	}
	return cands[0], nil
}

func locateImageCandidatesByWalk(root, id string, maxEntries int) ([]string, error) {
	if fi, err := os.Lstat(root); err != nil || !fi.IsDir() {
		return nil, ErrImageNotFound
	}
	bestRank := len(imageDatSuffixes)
	bestDir := ""
	sawTooLarge := false
	visited := 0
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		visited++
		if visited > maxEntries {
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		for rank, suffix := range imageDatSuffixes {
			if name != id+suffix {
				continue
			}
			fi, statErr := d.Info()
			if statErr != nil || !fi.Mode().IsRegular() {
				break
			}
			if fi.Size() > MaxImageDatBytes {
				sawTooLarge = true
				break
			}
			if rank < bestRank {
				bestRank = rank
				bestDir = filepath.Dir(path)
				if rank == 0 {
					return fs.SkipAll
				}
			}
			break
		}
		return nil
	})
	if bestDir == "" {
		if sawTooLarge {
			return nil, ErrImageTooLarge
		}
		return nil, ErrImageNotFound
	}
	return imageCandidatesInDir(bestDir, id)
}

// DetectDefaultXorKey samples up to 200 *_t.dat thumbnail files under attachDir
// and returns the most voted single-byte XOR key inferred from a JPEG EOI
// tail, defaulting to 0xD5. The walk itself is bounded.
func DetectDefaultXorKey(attachDir string) byte {
	if strings.TrimSpace(attachDir) == "" {
		return defaultImageXorKey
	}
	votes := map[byte]int{}
	sampled := 0
	visited := 0
	_ = filepath.WalkDir(attachDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		visited++
		if visited > defaultXorWalkLimit {
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		if sampled >= defaultXorSampleLimit {
			return fs.SkipAll
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), "_t.dat") {
			return nil
		}
		fi, statErr := d.Info()
		if statErr != nil || !fi.Mode().IsRegular() || fi.Size() < 2 || fi.Size() > MaxImageDatBytes {
			return nil
		}
		sampled++
		f, openErr := os.Open(path)
		if openErr != nil {
			return nil
		}
		var tail [2]byte
		_, readErr := f.ReadAt(tail[:], fi.Size()-2)
		_ = f.Close()
		if readErr != nil {
			return nil
		}
		k0 := tail[0] ^ 0xFF
		k1 := tail[1] ^ 0xD9
		if k0 == k1 {
			votes[k0]++
		}
		return nil
	})
	if len(votes) == 0 {
		return defaultImageXorKey
	}
	keys := make([]int, 0, len(votes))
	for k := range votes {
		keys = append(keys, int(k))
	}
	sort.Ints(keys)
	best := defaultImageXorKey
	bestCount := -1
	for _, kv := range keys {
		k := byte(kv)
		if votes[k] > bestCount {
			bestCount = votes[k]
			best = k
		}
	}
	return best
}

func isPrintableASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// parseImageAESKeyCandidates accepts a 16+ char ASCII key (first 16 bytes), a
// raw stored 16-byte key, or a 32-char hex string (ASCII prefix tried first,
// then hex-decoded bytes).
func parseImageAESKeyCandidates(raw string) ([][]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, ErrInvalidImageKey
	}
	var out [][]byte
	seen := map[string]bool{}
	add := func(b []byte) {
		if len(b) < 16 {
			return
		}
		k := string(b[:16])
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, append([]byte(nil), b[:16]...))
	}
	if len(trimmed) >= 16 && isPrintableASCII(trimmed) {
		add([]byte(trimmed))
	}
	if len(raw) == 16 {
		add([]byte(raw))
	}
	if len(trimmed) == 32 {
		if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == 16 {
			add(decoded)
		}
	}
	if len(out) == 0 {
		return nil, ErrInvalidImageKey
	}
	return out, nil
}

// VerifyImageAESKey parses rawKeyInput and verifies it against up to 3 V2 .dat
// samples found under attachDir (bounded walk). When no V2 samples exist, a
// parseable 16-byte key is accepted with verified=false.
func VerifyImageAESKey(attachDir string, rawKeyInput string) (key16 []byte, verified bool, sampleCount int, err error) {
	candidates, perr := parseImageAESKeyCandidates(rawKeyInput)
	if perr != nil {
		return nil, false, 0, ErrInvalidImageKey
	}
	samples := sampleV2ImageBlocks(attachDir)
	if len(samples) == 0 {
		return append([]byte(nil), candidates[0]...), false, 0, nil
	}
	for _, cand := range candidates {
		valid := 0
		for _, sample := range samples {
			if v2KeyDecryptsSample(cand, sample) {
				valid++
			}
		}
		if valid > 0 {
			return append([]byte(nil), cand...), true, len(samples), nil
		}
	}
	return nil, false, len(samples), ErrInvalidImageKey
}

func sampleV2ImageBlocks(attachDir string) [][]byte {
	if strings.TrimSpace(attachDir) == "" {
		return nil
	}
	if fi, err := os.Lstat(attachDir); err != nil || !fi.IsDir() {
		return nil
	}
	var samples [][]byte
	visited := 0
	_ = filepath.WalkDir(attachDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		visited++
		if visited > verifyWalkEntryLimit {
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		if len(samples) >= verifySampleLimit {
			return fs.SkipAll
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".dat") {
			return nil
		}
		fi, statErr := d.Info()
		if statErr != nil || !fi.Mode().IsRegular() || fi.Size() < verifyKeySampleBytes || fi.Size() > MaxImageDatBytes {
			return nil
		}
		f, openErr := os.Open(path)
		if openErr != nil {
			return nil
		}
		buf := make([]byte, verifyKeySampleBytes)
		_, readErr := io.ReadFull(f, buf)
		_ = f.Close()
		if readErr != nil {
			return nil
		}
		if !bytes.Equal(buf[:len(SIG_V2)], SIG_V2) {
			return nil
		}
		if binary.LittleEndian.Uint32(buf[6:10]) == 0 {
			return nil
		}
		samples = append(samples, append([]byte(nil), buf[15:31]...))
		return nil
	})
	return samples
}

func v2KeyDecryptsSample(key, ciphertext []byte) bool {
	if len(key) < 16 || len(ciphertext) < 16 {
		return false
	}
	block, err := aes.NewCipher(key[:16])
	if err != nil {
		return false
	}
	plain := make([]byte, 16)
	block.Decrypt(plain, ciphertext[:16])
	_, _, ok := detectImageFormat(plain)
	return ok
}

// ImageKeyProvider is optionally implemented by secret stores/backends that can
// supply the per-account WeChat image AES key.
type ImageKeyProvider interface {
	GetWeChatImageKey(ctx context.Context, wxid string) (string, error)
}

// ImageKeyWriter is optionally implemented by secret stores that can persist
// an offline-derived WeChat image AES key.
type ImageKeyWriter interface {
	SetWeChatImageKey(ctx context.Context, wxid, key string) error
}

// OfflineImageKeyResult holds a verified offline-derived V2 image AES key.
// Key is never serialized or logged.
type OfflineImageKeyResult struct {
	Wxid              string
	Key16             []byte
	XorKey            byte
	TemplatesVerified int
	Method            string
}

// DeriveV2ImageKeyOffline derives and verifies the WeChat 4.x V2 16-byte ASCII
// image AES key strictly offline without root or memory scanning.
//
// macOS WeChat 4.x stores account statistics files under
// <parent(wechatRoot)>/app_data/{net,ilink}/kvcomm/ whose filenames embed the
// numeric account code (e.g. key_<code>_*.statistic). The V2 AES key is
// MD5(str(code) + wxid)[:16] (with code & 0xff matching the .dat XOR key),
// verified via AES-128-ECB against real V2 .dat samples under msg/attach.
func DeriveV2ImageKeyOffline(wechatRoot string, acc *Account) (*OfflineImageKeyResult, error) {
	if acc == nil || strings.TrimSpace(acc.AccountDir) == "" {
		return nil, ErrNoAccounts
	}
	attachDir := filepath.Join(acc.AccountDir, "msg", "attach")
	samples, confirmedJpeg := sampleV2BlocksWithJpeg(attachDir)
	if len(samples) == 0 {
		return nil, ErrImageNotFound
	}
	xorKey := DetectDefaultXorKey(attachDir)

	appDataDir := filepath.Join(filepath.Dir(strings.TrimRight(wechatRoot, string(filepath.Separator))), "app_data")
	codes := collectKvcommCodes(appDataDir)
	if len(codes) == 0 {
		return nil, ErrImageKeyRequired
	}

	// Prioritize codes whose low byte matches the observed V2 .dat XOR key.
	ordered := make([]string, 0, len(codes))
	rest := make([]string, 0, len(codes))
	for _, c := range codes {
		n, err := strconv.ParseUint(c, 10, 64)
		if err != nil || n == 0 {
			continue
		}
		if byte(n&0xff) == xorKey {
			ordered = append(ordered, c)
		} else {
			rest = append(rest, c)
		}
	}
	ordered = append(ordered, rest...)

	wxidCandidates := []string{strings.TrimSpace(acc.Wxid)}
	if acc.FolderName != "" && acc.FolderName != acc.Wxid {
		wxidCandidates = append(wxidCandidates, strings.TrimSpace(acc.FolderName))
	}

	seen := map[string]struct{}{}
	tryCandidate := func(cand []byte) bool {
		if len(cand) != 16 {
			return false
		}
		ks := string(cand)
		if _, dup := seen[ks]; dup {
			return false
		}
		seen[ks] = struct{}{}
		for _, sample := range samples {
			if !v2KeyDecryptsStrict(cand, sample, confirmedJpeg) {
				return false
			}
		}
		return true
	}

	for _, code := range ordered {
		n, _ := strconv.ParseUint(code, 10, 64)
		codeXor := byte(n & 0xff)
		for _, wx := range wxidCandidates {
			if wx == "" {
				continue
			}
			sum := md5.Sum([]byte(code + wx))
			hexStr := hex.EncodeToString(sum[:])
			if tryCandidate([]byte(hexStr[:16])) {
				return &OfflineImageKeyResult{
					Wxid:              acc.Wxid,
					Key16:             []byte(hexStr[:16]),
					XorKey:            codeXor,
					TemplatesVerified: len(samples),
					Method:            "offline_kvcomm",
				}, nil
			}
		}
		// Fallback: md5(code)[:16]
		sum := md5.Sum([]byte(code))
		hexStr := hex.EncodeToString(sum[:])
		if tryCandidate([]byte(hexStr[:16])) {
			return &OfflineImageKeyResult{
				Wxid:              acc.Wxid,
				Key16:             []byte(hexStr[:16]),
				XorKey:            codeXor,
				TemplatesVerified: len(samples),
				Method:            "offline_kvcomm_code",
			}, nil
		}
	}
	return nil, ErrInvalidImageKey
}

func collectKvcommCodes(appDataDir string) []string {
	dirs := []string{
		filepath.Join(appDataDir, "net", "kvcomm"),
		filepath.Join(appDataDir, "ilink", "kvcomm"),
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, 8)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for i, ent := range entries {
			if i >= 500 {
				break
			}
			name := ent.Name()
			if !strings.HasSuffix(name, ".statistic") {
				continue
			}
			for _, m := range kvcommCodeRe.FindAllStringSubmatch(name, -1) {
				if len(m) < 2 {
					continue
				}
				code := m[1]
				if code == "0" {
					continue
				}
				if _, ok := seen[code]; !ok {
					seen[code] = struct{}{}
					out = append(out, code)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func sampleV2BlocksWithJpeg(attachDir string) ([][]byte, bool) {
	if strings.TrimSpace(attachDir) == "" {
		return nil, false
	}
	if fi, err := os.Lstat(attachDir); err != nil || !fi.IsDir() {
		return nil, false
	}
	xorKey := DetectDefaultXorKey(attachDir)
	var jpegSamples [][]byte
	var anySamples [][]byte
	jpegSeen := map[string]struct{}{}
	anySeen := map[string]struct{}{}
	visited := 0
	_ = filepath.WalkDir(attachDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		visited++
		if visited > verifyWalkEntryLimit {
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		if len(jpegSamples) >= verifySampleLimit {
			return fs.SkipAll
		}
		lower := strings.ToLower(d.Name())
		if !strings.HasSuffix(lower, ".dat") {
			return nil
		}
		fi, statErr := d.Info()
		if statErr != nil || !fi.Mode().IsRegular() || fi.Size() < verifyKeySampleBytes || fi.Size() > MaxImageDatBytes {
			return nil
		}
		f, openErr := os.Open(path)
		if openErr != nil {
			return nil
		}
		buf := make([]byte, verifyKeySampleBytes)
		_, readErr := io.ReadFull(f, buf)
		var tail2 [2]byte
		tailOK := false
		if readErr == nil && fi.Size() >= verifyKeySampleBytes+2 {
			if _, serr := f.ReadAt(tail2[:], fi.Size()-2); serr == nil {
				tailOK = true
			}
		}
		_ = f.Close()
		if readErr != nil || !bytes.Equal(buf[:len(SIG_V2)], SIG_V2) {
			return nil
		}
		aesSize := binary.LittleEndian.Uint32(buf[6:10])
		xorSize := binary.LittleEndian.Uint32(buf[10:14])
		if aesSize < 16 {
			return nil
		}
		blk := append([]byte(nil), buf[15:31]...)
		key := string(blk)
		if len(anySamples) < verifySampleLimit {
			if _, ok := anySeen[key]; !ok {
				anySeen[key] = struct{}{}
				anySamples = append(anySamples, blk)
			}
		}
		if tailOK && xorSize >= 2 && (tail2[0]^xorKey) == 0xFF && (tail2[1]^xorKey) == 0xD9 {
			if _, ok := jpegSeen[key]; !ok {
				jpegSeen[key] = struct{}{}
				jpegSamples = append(jpegSamples, blk)
				if len(jpegSamples) >= verifySampleLimit {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if len(jpegSamples) > 0 {
		return jpegSamples, true
	}
	return anySamples, false
}

// isStrongImageMagic reports whether data starts with an unambiguous multi-byte
// image signature. Unlike detectImageFormat it never accepts the 2-byte BMP
// "BM" magic or loose 4-byte prefixes, keeping offline V2 key guesses within a
// negligible false-positive budget.
func isStrongImageMagic(data []byte) bool {
	if isJPEGHeader(data) {
		return true
	}
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}) {
		return true
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))) {
		return true
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return true
	}
	return false
}

func v2KeyDecryptsStrict(key, ciphertext []byte, requireJpeg bool) bool {
	if len(key) < 16 || len(ciphertext) < 16 {
		return false
	}
	block, err := aes.NewCipher(key[:16])
	if err != nil {
		return false
	}
	plain := make([]byte, 16)
	block.Decrypt(plain, ciphertext[:16])
	if requireJpeg {
		return isJPEGHeader(plain)
	}
	return isStrongImageMagic(plain)
}

func (s *Service) autoKeyClock() time.Time {
	if s.autoKeyNow != nil {
		return s.autoKeyNow()
	}
	return time.Now()
}

// autoKeyInCooldown reports whether transparent offline V2 key derivation for
// wxid failed within the negative-cache TTL.
func (s *Service) autoKeyInCooldown(wxid string) bool {
	wxid = strings.TrimSpace(wxid)
	s.autoKeyNegMu.Lock()
	defer s.autoKeyNegMu.Unlock()
	ts, ok := s.autoKeyNeg[wxid]
	if !ok {
		return false
	}
	if s.autoKeyClock().Sub(ts) < autoImageKeyNegTTL {
		return true
	}
	delete(s.autoKeyNeg, wxid)
	return false
}

func (s *Service) recordAutoKeyFailure(wxid string) {
	wxid = strings.TrimSpace(wxid)
	s.autoKeyNegMu.Lock()
	defer s.autoKeyNegMu.Unlock()
	if s.autoKeyNeg == nil {
		s.autoKeyNeg = make(map[string]time.Time)
	}
	s.autoKeyNeg[wxid] = s.autoKeyClock()
}

func (s *Service) clearAutoKeyFailure(wxid string) {
	wxid = strings.TrimSpace(wxid)
	s.autoKeyNegMu.Lock()
	defer s.autoKeyNegMu.Unlock()
	delete(s.autoKeyNeg, wxid)
}

func (s *Service) deriveV2ImageKeyOffline(acc *Account) (*OfflineImageKeyResult, error) {
	if s.autoDeriveFn != nil {
		return s.autoDeriveFn(s.wechatRoot, acc)
	}
	return DeriveV2ImageKeyOffline(s.wechatRoot, acc)
}

// AutoDeriveV2ImageKey derives the account's V2 image AES key offline from
// WeChat kvcomm statistic filenames, verifies it against real V2 .dat samples,
// and saves it to the secret store when writable.
func (s *Service) AutoDeriveV2ImageKey(ctx context.Context, wxid string) (*OfflineImageKeyResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	acc, err := s.ResolveAccountContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	// Explicit user/API triggers always bypass and clear any failure cooldown.
	s.clearAutoKeyFailure(acc.Wxid)
	res, err := s.deriveV2ImageKeyOffline(acc)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, ErrInvalidImageKey
	}
	s.clearAutoKeyFailure(acc.Wxid)
	if writer, ok := s.keys.(ImageKeyWriter); ok && writer != nil {
		_ = writer.SetWeChatImageKey(ctx, acc.Wxid, string(res.Key16))
	}
	return res, nil
}

func (s *Service) imageKeyCandidates(ctx context.Context, wxid string) [][]byte {
	provider, ok := s.keys.(ImageKeyProvider)
	if !ok || provider == nil {
		return nil
	}
	stored, err := provider.GetWeChatImageKey(ctx, wxid)
	if err != nil || stored == "" {
		return nil
	}
	cands, perr := parseImageAESKeyCandidates(stored)
	if perr != nil {
		return nil
	}
	return cands
}

func (s *Service) defaultXorFor(attachDir string) byte {
	s.xorMu.Lock()
	defer s.xorMu.Unlock()
	if k, ok := s.xorCache[attachDir]; ok {
		return k
	}
	k := DetectDefaultXorKey(attachDir)
	if s.xorCache == nil {
		s.xorCache = map[string]byte{}
	}
	s.xorCache[attachDir] = k
	return k
}

// ReadDecryptedImage locates and decrypts one WeChat image message file for an
// account. It is strictly read-only on the live WeChat data directory.
func (s *Service) ReadDecryptedImage(ctx context.Context, wxid, imageID, talkerID string, ts int64) (*DecodedImage, error) {
	if !IsValidImageID(imageID) {
		return nil, ErrInvalidImageID
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	acc, err := s.ResolveAccountContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	cands, err := LocateImageDatCandidates(acc.AccountDir, talkerID, imageID, ts)
	if err != nil {
		return nil, err
	}
	var (
		unsupported error
		tooLarge    error
		lastErr     error
	)
	for _, path := range cands {
		img, rerr := s.readDecryptedImageFile(ctx, acc, path)
		if rerr == nil {
			return img, nil
		}
		if errors.Is(rerr, ErrImageKeyRequired) ||
			errors.Is(rerr, context.Canceled) ||
			errors.Is(rerr, context.DeadlineExceeded) {
			return nil, rerr
		}
		if errors.Is(rerr, ErrImageUnsupportedFormat) {
			unsupported = rerr
		} else if errors.Is(rerr, ErrImageTooLarge) {
			tooLarge = rerr
		}
		lastErr = rerr
	}
	if unsupported != nil {
		return nil, unsupported
	}
	if tooLarge != nil {
		return nil, tooLarge
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrImageNotFound
}

func (s *Service) readDecryptedImageFile(ctx context.Context, acc *Account, path string) (*DecodedImage, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrImageNotFound
		}
		return nil, errors.New("wechat: read image metadata failed")
	}
	if !fi.Mode().IsRegular() {
		return nil, ErrImageNotFound
	}
	if fi.Size() > MaxImageDatBytes {
		return nil, ErrImageTooLarge
	}
	if fi.Size() <= 0 {
		return nil, ErrImageNotFound
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("wechat: open image failed")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxImageDatBytes+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.New("wechat: read image failed")
	}
	if len(data) > MaxImageDatBytes {
		return nil, ErrImageTooLarge
	}
	attachDir := filepath.Join(acc.AccountDir, "msg", "attach")
	if len(data) >= len(SIG_V2) && bytes.Equal(data[:len(SIG_V2)], SIG_V2) {
		candidates := s.imageKeyCandidates(ctx, acc.Wxid)
		if len(candidates) == 0 {
			// Transparently derive and cache the V2 image key offline (zero sudo)
			// when Keychain does not yet have one. Failed derivations enter a
			// per-account cooldown so other images do not re-walk msg/attach.
			if !s.autoKeyInCooldown(acc.Wxid) {
				if derived, derr := s.deriveV2ImageKeyOffline(acc); derr == nil && derived != nil && len(derived.Key16) == 16 {
					s.clearAutoKeyFailure(acc.Wxid)
					if writer, ok := s.keys.(ImageKeyWriter); ok && writer != nil {
						_ = writer.SetWeChatImageKey(ctx, acc.Wxid, string(derived.Key16))
					}
					candidates = [][]byte{derived.Key16}
				} else {
					s.recordAutoKeyFailure(acc.Wxid)
				}
			}
		}
		if len(candidates) == 0 {
			return nil, ErrImageKeyRequired
		}
		xor := s.defaultXorFor(attachDir)
		var lastErr error = ErrInvalidImageKey
		for _, key := range candidates {
			img, derr := DecryptDatBytes(data, key, xor)
			if derr == nil {
				return img, nil
			}
			// A key that decrypted a valid wxgf container is correct; report the
			// real unsupported-format problem instead of an invalid key.
			if errors.Is(derr, ErrImageUnsupportedFormat) {
				return nil, derr
			}
			lastErr = derr
		}
		if errors.Is(lastErr, ErrImageDecryptFailed) {
			return nil, ErrInvalidImageKey
		}
		return nil, lastErr
	}
	return DecryptDatBytes(data, nil, s.defaultXorFor(attachDir))
}

func isV2ImageFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [6]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	return bytes.Equal(hdr[:], SIG_V2)
}
