package wechat

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testJPEGImage(n int) []byte {
	if n < 16 {
		n = 64
	}
	data := make([]byte, n)
	copy(data[:4], []byte{0xFF, 0xD8, 0xFF, 0xE0})
	for i := 4; i < n-2; i++ {
		data[i] = byte(i % 251)
	}
	data[n-2] = 0xFF
	data[n-1] = 0xD9
	return data
}

func testPNGImage(n int) []byte {
	if n < 16 {
		n = 64
	}
	data := make([]byte, n)
	copy(data[:8], []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	for i := 8; i < n; i++ {
		data[i] = byte(i)
	}
	return data
}

func pkcs7PadTest(data []byte, blockSize int) []byte {
	pad := blockSize - len(data)%blockSize
	out := append([]byte(nil), data...)
	for i := 0; i < pad; i++ {
		out = append(out, byte(pad))
	}
	return out
}

func aesECBEncryptTest(t *testing.T, key, plain []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key[:16])
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	if len(plain)%16 != 0 {
		t.Fatalf("plaintext length %d not block aligned", len(plain))
	}
	out := make([]byte, len(plain))
	for off := 0; off < len(plain); off += 16 {
		block.Encrypt(out[off:off+16], plain[off:off+16])
	}
	return out
}

func xorBytesTest(data []byte, key byte) []byte {
	out := make([]byte, len(data))
	for i, b := range data {
		out[i] = b ^ key
	}
	return out
}

// buildV2Dat constructs a WeChat V2 container with PKCS7-padded AES part, a
// plaintext middle and an XOR tail. aesPlainLen selects how many leading image
// bytes are AES encrypted; the rest is split into raw/xor halves.
func buildV2Dat(t *testing.T, magic, key, image []byte, aesPlainLen int, xorKey, padKey byte) []byte {
	t.Helper()
	if aesPlainLen <= 0 || aesPlainLen >= len(image) {
		t.Fatalf("invalid aesPlainLen %d for image len %d", aesPlainLen, len(image))
	}
	aesPlain := image[:aesPlainLen]
	rest := image[aesPlainLen:]
	mid := len(rest) / 2
	rawPart := rest[:mid]
	xorPlain := rest[mid:]
	enc := aesECBEncryptTest(t, key, pkcs7PadTest(aesPlain, 16))
	xorPart := xorBytesTest(xorPlain, xorKey)
	header := make([]byte, 15)
	copy(header[:6], magic)
	binary.LittleEndian.PutUint32(header[6:10], uint32(aesPlainLen))
	binary.LittleEndian.PutUint32(header[10:14], uint32(len(xorPart)))
	header[14] = padKey
	out := append(header, enc...)
	out = append(out, rawPart...)
	out = append(out, xorPart...)
	return out
}

func TestDecryptDatBytesPlaintextFormats(t *testing.T) {
	webp := append([]byte("RIFF"), []byte{1, 2, 3, 4}...)
	webp = append(webp, []byte("WEBP")...)
	webp = append(webp, make([]byte, 20)...)
	cases := []struct {
		name   string
		data   []byte
		format string
		mime   string
	}{
		{"jpg", testJPEGImage(64), "jpg", "image/jpeg"},
		{"png", testPNGImage(64), "png", "image/png"},
		{"webp", webp, "webp", "image/webp"},
		{"gif", append([]byte("GIF89a"), make([]byte, 20)...), "gif", "image/gif"},
		{"bmp", append([]byte("BM"), make([]byte, 20)...), "bmp", "image/bmp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img, err := DecryptDatBytes(tc.data, nil, 0xD5)
			if err != nil {
				t.Fatalf("DecryptDatBytes: %v", err)
			}
			if img.Encryption != ImageEncryptionPlaintext || img.Format != tc.format || img.MIME != tc.mime {
				t.Fatalf("got %+v", img)
			}
			if !bytes.Equal(img.Data, tc.data) {
				t.Fatal("plaintext payload was mutated")
			}
		})
	}
}

func TestDecryptDatBytesV1AndTailFingerprintRecovery(t *testing.T) {
	image := testJPEGImage(72)
	// XOR tail uses 0xAB while defaultXor is intentionally wrong (0xD5); the
	// JPEG EOI tail fingerprint must recover 0xAB.
	dat := buildV2Dat(t, SIG_V1, v1ImageAESKey, image, 20, 0xAB, 0)
	img, err := DecryptDatBytes(dat, nil, 0xD5)
	if err != nil {
		t.Fatalf("V1 decrypt: %v", err)
	}
	if img.Encryption != ImageEncryptionV1 || img.Format != "jpg" || img.MIME != "image/jpeg" {
		t.Fatalf("unexpected metadata: %+v", img)
	}
	if !bytes.Equal(img.Data, image) {
		t.Fatalf("decrypted image mismatch (len %d vs %d)", len(img.Data), len(image))
	}
}

func TestDecryptDatBytesV2WithPKCS7(t *testing.T) {
	key := []byte("0123456789abcdef")
	image := testJPEGImage(96)
	dat := buildV2Dat(t, SIG_V2, key, image, 21, 0x5C, 0)

	if _, err := DecryptDatBytes(dat, nil, 0xD5); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("missing key err = %v, want ErrImageKeyRequired", err)
	}
	if _, err := DecryptDatBytes(dat, []byte("short"), 0xD5); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("short key err = %v, want ErrImageKeyRequired", err)
	}
	if _, err := DecryptDatBytes(dat, []byte("wrong-key-123456"), 0xD5); !errors.Is(err, ErrInvalidImageKey) {
		t.Fatalf("wrong key err = %v, want ErrInvalidImageKey", err)
	}
	img, err := DecryptDatBytes(dat, key, 0xD5)
	if err != nil {
		t.Fatalf("V2 decrypt: %v", err)
	}
	if img.Encryption != ImageEncryptionV2 || img.Format != "jpg" {
		t.Fatalf("unexpected metadata: %+v", img)
	}
	if !bytes.Equal(img.Data, image) {
		t.Fatalf("decrypted image mismatch (len %d vs %d)", len(img.Data), len(image))
	}
}

func TestDecryptDatBytesV2FullBlockPaddingAndLegacyNoPadding(t *testing.T) {
	key := []byte("abcdefghijklmnop")

	// aesPlainLen 16 is block-aligned: PKCS7 adds a full 16-byte padding block,
	// so header aesSize + full aligned length (32) is the first candidate.
	image := testJPEGImage(48)
	dat := buildV2Dat(t, SIG_V2, key, image, 16, 0, 0)
	img, err := DecryptDatBytes(dat, key, 0xD5)
	if err != nil || !bytes.Equal(img.Data, image) {
		t.Fatalf("full-block padded V2 decrypt failed: %v", err)
	}

	// Fallback bare aesSize when header is block-aligned without padding and
	// the payload cannot accommodate an extra block.
	image2 := testJPEGImage(16)
	rawEnc := aesECBEncryptTest(t, key, image2[:16])
	rawHeader := make([]byte, 15)
	copy(rawHeader[:6], SIG_V2)
	binary.LittleEndian.PutUint32(rawHeader[6:10], 16)
	binary.LittleEndian.PutUint32(rawHeader[10:14], 0)
	noPad := append(rawHeader, rawEnc...)
	img2, err := DecryptDatBytes(noPad, key, 0xD5)
	if err != nil {
		t.Fatalf("block-aligned fallback decrypt failed: %v", err)
	}
	if !bytes.Equal(img2.Data, image2) {
		t.Fatalf("fallback output mismatch: %x vs %x", img2.Data[:4], image2[:4])
	}
}

func TestDecryptDatBytesLegacyXOR(t *testing.T) {
	for _, image := range [][]byte{testJPEGImage(80), testPNGImage(80)} {
		key := byte(0x5A)
		enc := xorBytesTest(image, key)
		img, err := DecryptDatBytes(enc, nil, 0xD5)
		if err != nil {
			t.Fatalf("legacy XOR decrypt: %v", err)
		}
		if img.Encryption != ImageEncryptionXOR {
			t.Fatalf("encryption = %q, want xor", img.Encryption)
		}
		if !bytes.Equal(img.Data, image) {
			t.Fatal("legacy XOR output mismatch")
		}
	}
	// Unknown payloads fail without panicking.
	if _, err := DecryptDatBytes([]byte("not an image at all"), nil, 0xD5); !errors.Is(err, ErrImageDecryptFailed) {
		t.Fatalf("garbage err = %v", err)
	}
}

func TestExtractImageID(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef"
	packed := append([]byte{0x01, 0x02, 0xff}, []byte("img:"+strings.ToUpper(id)+";end")...)
	if got := ExtractImageID(packed, `<msg/>`); got != id {
		t.Fatalf("packed extraction = %q, want %q", got, id)
	}
	// A longer hex run is not a 32-hex ID; XML md5 is used as fallback.
	notID := strings.Repeat("ab", 32)
	if got := ExtractImageID([]byte(notID), `<msg><img md5="`+strings.ToUpper(id)+`"/></msg>`); got != id {
		t.Fatalf("xml fallback = %q, want %q", got, id)
	}
	if got := ExtractImageID(nil, "plain text"); got != "" {
		t.Fatalf("empty extraction = %q", got)
	}
}

func makeAttachMonth(t *testing.T, accountDir, talker, month string) string {
	t.Helper()
	dir := filepath.Join(accountDir, "msg", "attach", md5Hex(talker), month, "Img")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeImageFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLocateImageDatPreferenceAndMonths(t *testing.T) {
	accountDir := t.TempDir()
	talker := "wxid_friend_locate"
	id := strings.Repeat("ab", 16)
	ts := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local).Unix()
	monthDir := makeAttachMonth(t, accountDir, talker, "2026-12")

	// Create all variants and verify preference order.
	for i, suffix := range imageDatSuffixes {
		if err := os.WriteFile(filepath.Join(monthDir, id+suffix), []byte{byte(i)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range imageDatSuffixes {
		got, err := LocateImageDat(accountDir, talker, id, ts)
		if err != nil {
			t.Fatalf("locate with suffix %s: %v", suffix, err)
		}
		if filepath.Base(got) != id+suffix {
			t.Fatalf("locate picked %s, want %s", filepath.Base(got), id+suffix)
		}
		if suffix != imageDatSuffixes[len(imageDatSuffixes)-1] {
			if err := os.Remove(got); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Uppercase ID is accepted and normalized. The remaining last suffix is
	// imageDatSuffixes' least-preferred entry.
	lastSuffix := imageDatSuffixes[len(imageDatSuffixes)-1]
	if got, err := LocateImageDat(accountDir, talker, strings.ToUpper(id), ts); err != nil || filepath.Base(got) != id+lastSuffix {
		t.Fatalf("uppercase locate: %q %v, want suffix %s", got, err, lastSuffix)
	}

	// Adjacent month (ts - 1 month) is checked for the direct O(1) path.
	account2 := t.TempDir()
	prevDir := makeAttachMonth(t, account2, talker, "2026-11")
	want := filepath.Join(prevDir, id+".dat")
	writeImageFile(t, want, []byte("prev-month"))
	got, err := LocateImageDat(account2, talker, id, ts)
	if err != nil || got != want {
		t.Fatalf("adjacent month lookup = %q %v, want %q", got, err, want)
	}

	// Month directories beyond the 3-month window are still scanned (bounded).
	account3 := t.TempDir()
	oldDir := makeAttachMonth(t, account3, talker, "2026-03")
	oldWant := filepath.Join(oldDir, id+"_h_M.dat")
	writeImageFile(t, oldWant, []byte("old-month"))
	got, err = LocateImageDat(account3, talker, id, ts)
	if err != nil || got != oldWant {
		t.Fatalf("old month lookup = %q %v, want %q", got, err, oldWant)
	}

	// Empty talker uses the bounded attach walk.
	account4 := t.TempDir()
	otherDir := makeAttachMonth(t, account4, "some_other_talker", "2025-01")
	walkWant := filepath.Join(otherDir, id+"_M.dat")
	writeImageFile(t, walkWant, []byte("walk"))
	got, err = LocateImageDat(account4, "", id, 0)
	if err != nil || got != walkWant {
		t.Fatalf("walk lookup = %q %v, want %q", got, err, walkWant)
	}
}

func TestLocateImageDatRejectsInvalidIDAndMissing(t *testing.T) {
	accountDir := t.TempDir()
	valid := strings.Repeat("cd", 16)
	for _, bad := range []string{
		"", "not-hex", strings.Repeat("cd", 15), valid + "0",
		"../" + valid, valid + "/../../etc/passwd", strings.Repeat("zz", 16),
	} {
		if _, err := LocateImageDat(accountDir, "wxid_x", bad, 0); !errors.Is(err, ErrInvalidImageID) {
			t.Fatalf("LocateImageDat(%q) err = %v, want ErrInvalidImageID", bad, err)
		}
		if _, err := LocateImageDat(accountDir, "", bad, 0); !errors.Is(err, ErrInvalidImageID) {
			t.Fatalf("walk LocateImageDat(%q) err = %v, want ErrInvalidImageID", bad, err)
		}
	}
	if _, err := LocateImageDat(accountDir, "wxid_x", valid, 0); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("missing err = %v, want ErrImageNotFound", err)
	}
	if _, err := LocateImageDat("", "", valid, 0); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("empty account err = %v, want ErrImageNotFound", err)
	}
}

func TestDetectDefaultXorKey(t *testing.T) {
	if got := DetectDefaultXorKey(t.TempDir()); got != 0xD5 {
		t.Fatalf("default XOR = 0x%02x, want 0xd5", got)
	}
	attach := t.TempDir()
	dir := filepath.Join(attach, "talker", "2026-12", "Img")
	for i := 0; i < 3; i++ {
		tail := []byte{0xFF, 0xD9}
		encoded := xorBytesTest(append(make([]byte, 30), tail...), 0x77)
		writeImageFile(t, filepath.Join(dir, "a"+string(rune('0'+i))+"_t.dat"), encoded)
	}
	writeImageFile(t, filepath.Join(dir, "b_t.dat"), xorBytesTest(append(make([]byte, 30), 0xFF, 0xD9), 0x33))
	if got := DetectDefaultXorKey(attach); got != 0x77 {
		t.Fatalf("voted XOR = 0x%02x, want 0x77", got)
	}
}

func TestVerifyImageAESKey(t *testing.T) {
	key := []byte("0123456789abcdef")
	image := testJPEGImage(80)
	dat := buildV2Dat(t, SIG_V2, key, image, 20, 0, 0)

	attach := t.TempDir()
	imgDir := filepath.Join(attach, md5Hex("wxid_a"), "2026-12", "Img")
	writeImageFile(t, filepath.Join(imgDir, strings.Repeat("11", 16)+".dat"), dat)

	gotKey, verified, samples, err := VerifyImageAESKey(attach, string(key))
	if err != nil || !verified || samples != 1 || !bytes.Equal(gotKey, key) {
		t.Fatalf("verify good key: key=%q verified=%v samples=%d err=%v", gotKey, verified, samples, err)
	}
	if _, _, _, err := VerifyImageAESKey(attach, "wrong-key-000000"); !errors.Is(err, ErrInvalidImageKey) {
		t.Fatalf("wrong key err = %v, want ErrInvalidImageKey", err)
	}
	if _, _, _, err := VerifyImageAESKey(attach, "short"); !errors.Is(err, ErrInvalidImageKey) {
		t.Fatalf("short key err = %v, want ErrInvalidImageKey", err)
	}

	// No V2 samples: a valid key is accepted but not verified.
	emptyAttach := t.TempDir()
	gotKey, verified, samples, err = VerifyImageAESKey(emptyAttach, string(key))
	if err != nil || verified || samples != 0 || !bytes.Equal(gotKey, key) {
		t.Fatalf("no-sample verify: key=%q verified=%v samples=%d err=%v", gotKey, verified, samples, err)
	}

	// 32-char hex key: ASCII prefix fails the sample, hex-decoded key verifies.
	randKey := []byte{0x10, 0x22, 0x34, 0x46, 0x58, 0x6a, 0x7c, 0x8e, 0x90, 0xa2, 0xb4, 0xc6, 0xd8, 0xea, 0xfc, 0x0e}
	hexKey := hex.EncodeToString(randKey)
	hexDat := buildV2Dat(t, SIG_V2, randKey, image, 20, 0, 0)
	hexAttach := t.TempDir()
	writeImageFile(t, filepath.Join(hexAttach, md5Hex("wxid_b"), "2026-12", "Img", strings.Repeat("22", 16)+".dat"), hexDat)
	gotKey, verified, samples, err = VerifyImageAESKey(hexAttach, hexKey)
	if err != nil || !verified || samples != 1 || !bytes.Equal(gotKey, randKey) {
		t.Fatalf("hex key verify: key=%x verified=%v samples=%d err=%v", gotKey, verified, samples, err)
	}
}

type imageTestKeyStore struct {
	mu        sync.RWMutex
	dbKeys    map[string]string
	imageKeys map[string]string
}

func (s *imageTestKeyStore) GetWeChatKeys(ctx context.Context, wxid string) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]string{}
	for k, v := range s.dbKeys {
		out[k] = v
	}
	return out, nil
}

func (s *imageTestKeyStore) GetWeChatImageKey(ctx context.Context, wxid string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.imageKeys[wxid], nil
}

func (s *imageTestKeyStore) SetWeChatImageKey(ctx context.Context, wxid, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.imageKeys == nil {
		s.imageKeys = map[string]string{}
	}
	s.imageKeys[wxid] = key
	return nil
}

func newImageTestService(t *testing.T, root string, keys *imageTestKeyStore) *Service {
	t.Helper()
	return NewService(ServiceOptions{
		WeChatRoot:    root,
		DecryptedRoot: t.TempDir(),
		SnapshotRoot:  t.TempDir(),
		Keys:          keys,
		Page1Retries:  -1,
		RetryBackoff:  time.Millisecond,
	})
}

func TestReadDecryptedImageService(t *testing.T) {
	root := t.TempDir()
	folder := "wxid_imgaccount_a1b2"
	accountDir := filepath.Join(root, folder)
	if err := os.MkdirAll(filepath.Join(accountDir, "db_storage"), 0o700); err != nil {
		t.Fatal(err)
	}
	wxid := "wxid_imgaccount"
	talker := "wxid_talker_img"
	ts := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local).Unix()
	imgDir := filepath.Join(accountDir, "msg", "attach", md5Hex(talker), "2026-12", "Img")

	keys := &imageTestKeyStore{}
	svc := newImageTestService(t, root, keys)
	ctx := context.Background()

	// Plaintext JPEG with _h.dat preference.
	plainID := strings.Repeat("31", 16)
	plain := testJPEGImage(64)
	writeImageFile(t, filepath.Join(imgDir, plainID+"_h.dat"), plain)
	writeImageFile(t, filepath.Join(imgDir, plainID+".dat"), []byte("lower-priority"))
	img, err := svc.ReadDecryptedImage(ctx, "", plainID, talker, ts)
	if err != nil {
		t.Fatalf("read plaintext: %v", err)
	}
	if img.Encryption != ImageEncryptionPlaintext || img.Format != "jpg" || !bytes.Equal(img.Data, plain) {
		t.Fatalf("plaintext result: %+v", img)
	}

	// V2 image: missing key -> ErrImageKeyRequired, then key set -> decrypts.
	key := []byte("0123456789abcdef")
	v2ID := strings.Repeat("32", 16)
	v2Image := testJPEGImage(72)
	v2Dat := buildV2Dat(t, SIG_V2, key, v2Image, 20, 0x44, 0)
	writeImageFile(t, filepath.Join(imgDir, v2ID+".dat"), v2Dat)
	if _, err := svc.ReadDecryptedImage(ctx, "", v2ID, talker, ts); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("V2 without key err = %v, want ErrImageKeyRequired", err)
	}
	_ = keys.SetWeChatImageKey(ctx, wxid, string(key))
	img, err = svc.ReadDecryptedImage(ctx, "", v2ID, talker, ts)
	if err != nil {
		t.Fatalf("V2 with key: %v", err)
	}
	if img.Encryption != ImageEncryptionV2 || !bytes.Equal(img.Data, v2Image) {
		t.Fatalf("V2 result mismatch: %+v", img)
	}

	// Oversized file is rejected before loading.
	bigID := strings.Repeat("33", 16)
	bigPath := filepath.Join(imgDir, bigID+".dat")
	writeImageFile(t, bigPath, []byte{0xFF})
	if err := os.Truncate(bigPath, MaxImageDatBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadDecryptedImage(ctx, "", bigID, talker, ts); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("oversized err = %v, want ErrImageTooLarge", err)
	}

	// Missing and invalid IDs.
	if _, err := svc.ReadDecryptedImage(ctx, "", strings.Repeat("34", 16), talker, ts); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("missing err = %v, want ErrImageNotFound", err)
	}
	if _, err := svc.ReadDecryptedImage(ctx, "", "not-valid", talker, ts); !errors.Is(err, ErrInvalidImageID) {
		t.Fatalf("invalid id err = %v, want ErrInvalidImageID", err)
	}
}

func TestDeriveV2ImageKeyOfflineAndAutoDecrypt(t *testing.T) {
	base := t.TempDir()
	wechatRoot := filepath.Join(base, "xwechat_files")
	wxid := "wxid_offline_test"
	folder := wxid + "_ab12"
	accountDir := filepath.Join(wechatRoot, folder)
	if err := os.MkdirAll(filepath.Join(accountDir, "db_storage"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Simulate macOS WeChat 4.x app_data/net/kvcomm/key_<code>_*.statistic.
	code := "100000123"
	xorByte := byte(100000123 & 0xff) // 0x7b
	derivedKey := []byte(md5Hex(code + wxid)[:16])

	kvcommDir := filepath.Join(base, "app_data", "net", "kvcomm")
	writeImageFile(t, filepath.Join(kvcommDir, "key_123456_0.statistic"), []byte("noise"))
	writeImageFile(t, filepath.Join(kvcommDir, "key_"+code+"_20261224.statistic"), []byte("ok"))

	talker := "wxid_friend_v2"
	ts := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local).Unix()
	imgDir := filepath.Join(accountDir, "msg", "attach", md5Hex(talker), "2026-12", "Img")
	v2ID := strings.Repeat("9a", 16)
	v2Image := testJPEGImage(96)
	v2Dat := buildV2Dat(t, SIG_V2, derivedKey, v2Image, 24, xorByte, 0)
	writeImageFile(t, filepath.Join(imgDir, v2ID+"_t.dat"), v2Dat)

	acc := &Account{Wxid: wxid, FolderName: folder, AccountDir: accountDir}
	res, err := DeriveV2ImageKeyOffline(wechatRoot, acc)
	if err != nil {
		t.Fatalf("DeriveV2ImageKeyOffline: %v", err)
	}
	if !bytes.Equal(res.Key16, derivedKey) || res.XorKey != xorByte || res.TemplatesVerified != 1 || res.Method != "offline_kvcomm" {
		t.Fatalf("unexpected offline result: %+v", res)
	}

	// Service.ReadDecryptedImage transparently derives and persists the V2 key when Keychain is empty.
	keys := &imageTestKeyStore{}
	svc := newImageTestService(t, wechatRoot, keys)
	img, err := svc.ReadDecryptedImage(context.Background(), "", v2ID, talker, ts)
	if err != nil {
		t.Fatalf("transparent offline auto-decrypt failed: %v", err)
	}
	if img.Encryption != ImageEncryptionV2 || img.Format != "jpg" || !bytes.Equal(img.Data, v2Image) {
		t.Fatalf("decoded V2 mismatch: %+v", img)
	}
	stored, err := keys.GetWeChatImageKey(context.Background(), wxid)
	if err != nil || stored != string(derivedKey) {
		t.Fatalf("auto-derived key not persisted: stored=%q err=%v want=%q", stored, err, string(derivedKey))
	}
}

func TestV2KeyDecryptsStrictStrongMagic(t *testing.T) {
	key := []byte("0123456789abcdef")
	encrypt := func(plain []byte) []byte {
		block := make([]byte, 16)
		copy(block, plain)
		return aesECBEncryptTest(t, key, block)
	}
	webp := append([]byte("RIFF"), append([]byte{1, 2, 3, 4}, []byte("WEBP\x00\x00")...)...)
	cases := []struct {
		name        string
		plain       []byte
		requireJpeg bool
		want        bool
	}{
		{"jpeg-strong-magic", []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3}, false, true},
		{"jpeg-strong-magic-require-jpeg", []byte{0xFF, 0xD8, 0xFF, 0xDB, 1, 2, 3}, true, true},
		{"jpeg-invalid-4th-byte", []byte{0xFF, 0xD8, 0xFF, 0x00, 1, 2, 3}, false, false},
		{"jpeg-invalid-4th-byte-require-jpeg", []byte{0xFF, 0xD8, 0xFF, 0x00, 1, 2, 3}, true, false},
		{"bmp-2byte-magic-rejected", []byte("BM\x00\x00\x00\x00\x00\x00"), false, false},
		{"png-8byte-magic", []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0, 0}, false, true},
		{"png-require-jpeg", []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0, 0}, true, false},
		{"png-4byte-prefix-rejected", []byte{0x89, 0x50, 0x4E, 0x47, 0, 0, 0, 0, 0, 0, 0, 0}, false, false},
		{"gif87a", []byte("GIF87a\x01\x00"), false, true},
		{"gif89a-require-jpeg", []byte("GIF89a\x01\x00"), true, false},
		{"gif-prefix-only-rejected", []byte("GIF8\x00\x00"), false, false},
		{"webp-12byte-magic", webp, false, true},
		{"webp-require-jpeg", webp, true, false},
		{"wxgf-rejected", []byte("wxgf000011112222"), false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cipher := encrypt(tc.plain)
			if got := v2KeyDecryptsStrict(key, cipher, tc.requireJpeg); got != tc.want {
				t.Fatalf("v2KeyDecryptsStrict(requireJpeg=%v) = %v, want %v", tc.requireJpeg, got, tc.want)
			}
		})
	}
	valid := encrypt([]byte{0xFF, 0xD8, 0xFF, 0xE0})
	if v2KeyDecryptsStrict([]byte("fedcba9876543210"), valid, false) {
		t.Fatal("wrong key accepted")
	}
	if v2KeyDecryptsStrict([]byte("short"), valid, false) || v2KeyDecryptsStrict(key, make([]byte, 8), false) {
		t.Fatal("short key/ciphertext accepted")
	}
}

func TestDecryptDatBytesWxgfUnsupported(t *testing.T) {
	key := []byte("0123456789abcdef")
	wxgf := append([]byte("wxgf"), bytes.Repeat([]byte{0xAB}, 72)...)

	// Plaintext wxgf payload.
	if _, err := DecryptDatBytes(wxgf, nil, 0xD5); !errors.Is(err, ErrImageUnsupportedFormat) {
		t.Fatalf("plaintext wxgf err = %v, want ErrImageUnsupportedFormat", err)
	}
	// V2 container wrapping wxgf.
	v2Dat := buildV2Dat(t, SIG_V2, key, wxgf, 20, 0x44, 0)
	if _, err := DecryptDatBytes(v2Dat, key, 0xD5); !errors.Is(err, ErrImageUnsupportedFormat) {
		t.Fatalf("V2 wxgf err = %v, want ErrImageUnsupportedFormat", err)
	}
	// A wrong key must still report invalid key, never unsupported format.
	if _, err := DecryptDatBytes(v2Dat, []byte("wrong-key-123456"), 0xD5); !errors.Is(err, ErrInvalidImageKey) {
		t.Fatalf("V2 wxgf wrong key err = %v, want ErrInvalidImageKey", err)
	}
	// V1 container wrapping wxgf.
	v1Dat := buildV2Dat(t, SIG_V1, v1ImageAESKey, wxgf, 20, 0x44, 0)
	if _, err := DecryptDatBytes(v1Dat, nil, 0xD5); !errors.Is(err, ErrImageUnsupportedFormat) {
		t.Fatalf("V1 wxgf err = %v, want ErrImageUnsupportedFormat", err)
	}
	// Legacy single-byte XOR wxgf.
	if _, err := DecryptDatBytes(xorBytesTest(wxgf, 0x5A), nil, 0xD5); !errors.Is(err, ErrImageUnsupportedFormat) {
		t.Fatalf("XOR wxgf err = %v, want ErrImageUnsupportedFormat", err)
	}
}

func TestReadDecryptedImageWxgfFallback(t *testing.T) {
	root := t.TempDir()
	folder := "wxid_imgwxgf_a1b2"
	accountDir := filepath.Join(root, folder)
	if err := os.MkdirAll(filepath.Join(accountDir, "db_storage"), 0o700); err != nil {
		t.Fatal(err)
	}
	wxid := "wxid_imgwxgf"
	talker := "wxid_talker_wxgf"
	ts := time.Date(2026, 12, 21, 9, 0, 0, 0, time.Local).Unix()
	imgDir := filepath.Join(accountDir, "msg", "attach", md5Hex(talker), "2026-12", "Img")
	key := []byte("0123456789abcdef")
	wxgf := append([]byte("wxgf"), bytes.Repeat([]byte{0xAB}, 80)...)
	jpeg := testJPEGImage(64)

	keys := &imageTestKeyStore{}
	_ = keys.SetWeChatImageKey(context.Background(), wxid, string(key))
	svc := newImageTestService(t, root, keys)
	ctx := context.Background()

	// V2 wxgf .dat + V2 JPEG _t.dat: candidates in preference order, fallback
	// decrypts the sibling thumbnail instead of failing with invalid key.
	fallbackID := strings.Repeat("51", 16)
	writeImageFile(t, filepath.Join(imgDir, fallbackID+".dat"),
		buildV2Dat(t, SIG_V2, key, wxgf, 20, 0x44, 0))
	writeImageFile(t, filepath.Join(imgDir, fallbackID+"_t.dat"),
		buildV2Dat(t, SIG_V2, key, jpeg, 20, 0x44, 0))
	cands, err := LocateImageDatCandidates(accountDir, talker, fallbackID, ts)
	if err != nil || len(cands) != 2 ||
		filepath.Base(cands[0]) != fallbackID+".dat" ||
		filepath.Base(cands[1]) != fallbackID+"_t.dat" {
		t.Fatalf("candidates = %v err=%v", cands, err)
	}
	img, err := svc.ReadDecryptedImage(ctx, "", fallbackID, talker, ts)
	if err != nil {
		t.Fatalf("wxgf fallback read: %v", err)
	}
	if img.Encryption != ImageEncryptionV2 || img.Format != "jpg" || !bytes.Equal(img.Data, jpeg) {
		t.Fatalf("wxgf fallback result mismatch: %+v", img)
	}
	// The bounded walk path resolves the same sibling fallback without talker.
	img, err = svc.ReadDecryptedImage(ctx, "", fallbackID, "", ts)
	if err != nil || img.Encryption != ImageEncryptionV2 || !bytes.Equal(img.Data, jpeg) {
		t.Fatalf("walk wxgf fallback: img=%+v err=%v", img, err)
	}

	// Only wxgf .dat: ErrImageUnsupportedFormat propagates (not ErrInvalidImageKey).
	wxgfOnlyID := strings.Repeat("52", 16)
	writeImageFile(t, filepath.Join(imgDir, wxgfOnlyID+".dat"),
		buildV2Dat(t, SIG_V2, key, wxgf, 20, 0x44, 0))
	if _, err := svc.ReadDecryptedImage(ctx, "", wxgfOnlyID, talker, ts); !errors.Is(err, ErrImageUnsupportedFormat) {
		t.Fatalf("wxgf-only err = %v, want ErrImageUnsupportedFormat", err)
	}

	// Oversized _h.dat + readable _t.dat falls back to the thumbnail.
	bigID := strings.Repeat("53", 16)
	bigPath := filepath.Join(imgDir, bigID+"_h.dat")
	writeImageFile(t, bigPath, []byte{0xFF})
	if err := os.Truncate(bigPath, MaxImageDatBytes+1); err != nil {
		t.Fatal(err)
	}
	writeImageFile(t, filepath.Join(imgDir, bigID+"_t.dat"), jpeg)
	img, err = svc.ReadDecryptedImage(ctx, "", bigID, talker, ts)
	if err != nil || !bytes.Equal(img.Data, jpeg) {
		t.Fatalf("oversized _h.dat fallback: img=%+v err=%v", img, err)
	}

	// All candidates oversized still yields ErrImageTooLarge.
	allBigID := strings.Repeat("54", 16)
	allBigPath := filepath.Join(imgDir, allBigID+"_h.dat")
	writeImageFile(t, allBigPath, []byte{0xFF})
	if err := os.Truncate(allBigPath, MaxImageDatBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadDecryptedImage(ctx, "", allBigID, talker, ts); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("all-oversized err = %v, want ErrImageTooLarge", err)
	}
}

func TestTransparentV2ImageKeyNegativeCache(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "xwechat_files")
	wxid := "wxid_negcache_test"
	accountDir := filepath.Join(root, wxid+"_cd34")
	if err := os.MkdirAll(filepath.Join(accountDir, "db_storage"), 0o700); err != nil {
		t.Fatal(err)
	}
	talker := "wxid_friend_neg"
	ts := time.Date(2026, 12, 24, 11, 0, 0, 0, time.Local).Unix()
	imgDir := filepath.Join(accountDir, "msg", "attach", md5Hex(talker), "2026-12", "Img")
	key := []byte("0123456789abcdef")
	image := testJPEGImage(96)
	id := strings.Repeat("7c", 16)
	writeImageFile(t, filepath.Join(imgDir, id+".dat"), buildV2Dat(t, SIG_V2, key, image, 24, 0x33, 0))

	keys := &imageTestKeyStore{}
	svc := newImageTestService(t, root, keys)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	calls := 0
	svc.autoKeyNow = func() time.Time { return now }
	svc.autoDeriveFn = func(string, *Account) (*OfflineImageKeyResult, error) {
		calls++
		return nil, ErrInvalidImageKey
	}
	ctx := context.Background()

	// First failing derivation records the cooldown; the second read reuses it.
	if _, err := svc.ReadDecryptedImage(ctx, "", id, talker, ts); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("first read err = %v, want ErrImageKeyRequired", err)
	}
	if calls != 1 {
		t.Fatalf("derive calls = %d, want 1", calls)
	}
	if _, err := svc.ReadDecryptedImage(ctx, "", id, talker, ts); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("cached read err = %v, want ErrImageKeyRequired", err)
	}
	if calls != 1 {
		t.Fatalf("derive calls during cooldown = %d, want 1", calls)
	}

	// Cooldown expires after TTL and derivation is retried.
	now = now.Add(autoImageKeyNegTTL + time.Second)
	if _, err := svc.ReadDecryptedImage(ctx, "", id, talker, ts); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("expired read err = %v, want ErrImageKeyRequired", err)
	}
	if calls != 2 {
		t.Fatalf("derive calls after TTL = %d, want 2", calls)
	}

	// Explicit AutoDeriveV2ImageKey bypasses an active cooldown.
	now = now.Add(10 * time.Second)
	if _, err := svc.AutoDeriveV2ImageKey(ctx, wxid); !errors.Is(err, ErrInvalidImageKey) {
		t.Fatalf("explicit derive err = %v, want ErrInvalidImageKey", err)
	}
	if calls != 3 {
		t.Fatalf("explicit derive calls = %d, want 3", calls)
	}
	// The explicit attempt cleared the cooldown, so reads derive again immediately.
	if _, err := svc.ReadDecryptedImage(ctx, "", id, talker, ts); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("post-clear read err = %v, want ErrImageKeyRequired", err)
	}
	if calls != 4 {
		t.Fatalf("post-clear derive calls = %d, want 4", calls)
	}
	if _, err := svc.ReadDecryptedImage(ctx, "", id, talker, ts); !errors.Is(err, ErrImageKeyRequired) {
		t.Fatalf("re-cooled read err = %v, want ErrImageKeyRequired", err)
	}
	if calls != 4 {
		t.Fatalf("re-cooled derive calls = %d, want 4", calls)
	}

	// After expiry a successful derivation decrypts the image, clears the
	// cooldown and persists the key.
	now = now.Add(autoImageKeyNegTTL + time.Second)
	svc.autoDeriveFn = func(_ string, acc *Account) (*OfflineImageKeyResult, error) {
		calls++
		return &OfflineImageKeyResult{Wxid: acc.Wxid, Key16: append([]byte(nil), key...), Method: "test"}, nil
	}
	img, err := svc.ReadDecryptedImage(ctx, "", id, talker, ts)
	if err != nil {
		t.Fatalf("derived read: %v", err)
	}
	if img.Encryption != ImageEncryptionV2 || !bytes.Equal(img.Data, image) {
		t.Fatalf("derived image mismatch: %+v", img)
	}
	if calls != 5 {
		t.Fatalf("successful derive calls = %d, want 5", calls)
	}
	if svc.autoKeyInCooldown(wxid) {
		t.Fatal("cooldown should be cleared after successful derivation")
	}
	stored, err := keys.GetWeChatImageKey(ctx, wxid)
	if err != nil || stored != string(key) {
		t.Fatalf("stored image key = %q err=%v want=%q", stored, err, string(key))
	}

	// Explicit AutoDeriveV2ImageKey succeeds even while cooldown is active and
	// clears it on success.
	if _, err := svc.ReadDecryptedImage(ctx, "", id, talker, ts); err != nil {
		t.Fatalf("cached key read: %v", err)
	}
	svc.recordAutoKeyFailure(wxid)
	if !svc.autoKeyInCooldown(wxid) {
		t.Fatal("expected active cooldown")
	}
	if _, err := svc.AutoDeriveV2ImageKey(ctx, wxid); err != nil {
		t.Fatalf("explicit success derive: %v", err)
	}
	if calls != 6 {
		t.Fatalf("explicit success derive calls = %d, want 6", calls)
	}
	if svc.autoKeyInCooldown(wxid) {
		t.Fatal("cooldown should be cleared after explicit success")
	}
}
