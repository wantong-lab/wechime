package scan

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fakeRegionReader struct {
	chunks  [][]byte
	maxSeen int64
	stopped bool
	regions int
}

func (f *fakeRegionReader) readRegions(ctx context.Context, maxBytes int64, onChunk func([]byte) bool) (int, int64, error) {
	f.maxSeen = maxBytes
	var scanned int64
	for _, chunk := range f.chunks {
		if err := ctx.Err(); err != nil {
			return f.regions, scanned, err
		}
		if scanned >= maxBytes {
			break
		}
		data := chunk
		if int64(len(data)) > maxBytes-scanned {
			data = data[:maxBytes-scanned]
		}
		f.regions++
		scanned += int64(len(data))
		if !onChunk(data) {
			f.stopped = true
			break
		}
	}
	return f.regions, scanned, nil
}

func imagePlain16(kind string) []byte {
	b := make([]byte, 16)
	for i := range b {
		b[i] = byte(0x10 + i)
	}
	switch kind {
	case "jpg":
		copy(b[:4], []byte{0xFF, 0xD8, 0xFF, 0xE0})
	case "png":
		copy(b[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	case "webp":
		copy(b[0:4], "RIFF")
		copy(b[8:12], "WEBP")
	case "gif":
		copy(b[:6], "GIF89a")
	}
	return b
}

func writeV2DatFixture(t *testing.T, path string, key []byte, kind string) {
	t.Helper()
	if len(key) != 16 {
		t.Fatalf("key must be 16 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	var plain, cipherText [16]byte
	copy(plain[:], imagePlain16(kind))
	block.Encrypt(cipherText[:], plain[:])
	header := make([]byte, imageKeyHeaderSize)
	copy(header[:6], []byte{0x07, 0x08, 'V', '2', 0x08, 0x07})
	binary.LittleEndian.PutUint32(header[6:10], 16)
	binary.LittleEndian.PutUint32(header[10:14], 0)
	data := append(header, cipherText[:]...)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeV1DatFixture(t *testing.T, path string) {
	t.Helper()
	header := make([]byte, imageKeyHeaderSize)
	copy(header[:6], []byte{0x07, 0x08, 'V', '1', 0x08, 0x07})
	binary.LittleEndian.PutUint32(header[6:10], 16)
	data := append(header, make([]byte, 16)...)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScanImageKeyNoTemplates(t *testing.T) {
	dir := t.TempDir()
	writeV1DatFixture(t, filepath.Join(dir, "a", "Img", strings.Repeat("a1", 16)+".dat"))
	res, err := ScanImageKey(context.Background(), dir, ImageScanOptions{})
	if !errors.Is(err, ErrNoV2ImageTemplates) {
		t.Fatalf("expected ErrNoV2ImageTemplates, got %v", err)
	}
	if res == nil || res.OK || len(res.Key) != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, err := ScanImageKey(context.Background(), filepath.Join(dir, "missing"), ImageScanOptions{}); !errors.Is(err, ErrNoV2ImageTemplates) {
		t.Fatalf("missing dir error = %v", err)
	}
	if _, err := ScanImageKey(context.Background(), "", ImageScanOptions{}); !errors.Is(err, ErrNoV2ImageTemplates) {
		t.Fatalf("empty dir error = %v", err)
	}
}

func TestVerifyImageKeyCandidateRequiresAllTemplates(t *testing.T) {
	k1 := []byte("0123456789abcdef")
	k2 := []byte("fedcba9876543210")
	makeTpl := func(key []byte, kind string) imageKeyTemplate {
		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatal(err)
		}
		var plain, out [16]byte
		copy(plain[:], imagePlain16(kind))
		block.Encrypt(out[:], plain[:])
		return imageKeyTemplate(out)
	}
	all := []imageKeyTemplate{
		makeTpl(k1, "jpg"),
		makeTpl(k1, "png"),
		makeTpl(k1, "webp"),
		makeTpl(k1, "gif"),
	}
	if !verifyImageKeyCandidate(k1, all, false) {
		t.Fatal("correct key should verify against all image magics")
	}
	if verifyImageKeyCandidate(k2, all, false) {
		t.Fatal("wrong key must not verify")
	}
	// Candidate matching only one template must be rejected.
	mixed := []imageKeyTemplate{makeTpl(k1, "jpg"), makeTpl(k2, "png")}
	if verifyImageKeyCandidate(k1, mixed, false) || verifyImageKeyCandidate(k2, mixed, false) {
		t.Fatal("key matching only a subset of templates must be rejected")
	}
	if verifyImageKeyCandidate(k1, nil, false) {
		t.Fatal("empty templates must not verify")
	}
}

func TestScanImageKeyFindsKeyAndMasksResult(t *testing.T) {
	attach := t.TempDir()
	key := []byte("0123456789abcdef")
	files := []struct {
		name string
		kind string
	}{
		{"1", "jpg"},
		{"2", "png"},
		{"3", "webp"},
		{"4", "gif"},
	}
	for _, f := range files {
		p := filepath.Join(attach, "talker", "2026-12", "Img", strings.Repeat(f.name, 32)+".dat")
		writeV2DatFixture(t, p, key, f.kind)
	}
	writeV1DatFixture(t, filepath.Join(attach, "talker", "2026-12", "Img", strings.Repeat("v1", 16)+".dat"))

	wrong := []byte("abcdef0123456789")
	reader := &fakeRegionReader{chunks: [][]byte{
		append([]byte("prefix junk "), []byte(string(wrong)+" trailing")...),
		// Valid key split across a chunk boundary to exercise overlap handling.
		[]byte("noise 01234567"),
		[]byte("89abcdef end"),
	}}
	res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{reader: reader})
	if err != nil {
		t.Fatalf("ScanImageKey: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected key found: %+v", res)
	}
	if string(res.Key) != string(key) {
		t.Fatalf("key = %q, want %q", res.Key, key)
	}
	if res.TemplatesVerified != imageKeyTemplateLimit {
		t.Fatalf("TemplatesVerified = %d, want %d (walk/sample cap)", res.TemplatesVerified, imageKeyTemplateLimit)
	}
	if res.RegionsScanned != 3 || res.BytesScanned <= 0 || res.CandidatesTested < 2 {
		t.Fatalf("stats = %+v", res)
	}
	if res.ElapsedMS < 0 {
		t.Fatalf("elapsed = %d", res.ElapsedMS)
	}
	// Raw key must never appear in String(), JSON or message.
	if strings.Contains(res.String(), string(key)) || strings.Contains(res.Message, string(key)) {
		t.Fatalf("result string leaked key: %s / %s", res.String(), res.Message)
	}
	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), string(key)) || strings.Contains(string(encoded), `"Key"`) || strings.Contains(string(encoded), `"key"`) {
		t.Fatalf("JSON leaked key field: %s", encoded)
	}
}

func TestScanImageKeyRejectsPartialTemplateMatch(t *testing.T) {
	attach := t.TempDir()
	k1 := []byte("0123456789abcdef")
	k2 := []byte("fedcba9876543210")
	writeV2DatFixture(t, filepath.Join(attach, "x", strings.Repeat("a1", 16)+".dat"), k1, "jpg")
	writeV2DatFixture(t, filepath.Join(attach, "x", strings.Repeat("a2", 16)+".dat"), k2, "png")
	// Memory contains both keys, but neither decrypts ALL sampled templates.
	chunks := [][]byte{
		[]byte("..." + string(k1) + "..." + string(k2) + "..."),
	}
	res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{reader: &fakeRegionReader{chunks: chunks}})
	if err != nil {
		t.Fatalf("ScanImageKey: %v", err)
	}
	if res.OK || len(res.Key) != 0 {
		t.Fatalf("partial match accepted: %+v", res)
	}
	if res.CandidatesTested != 2 || res.TemplatesVerified != 0 {
		t.Fatalf("stats = %+v", res)
	}
}

func TestScanImageKey32CharHexPrefix(t *testing.T) {
	attach := t.TempDir()
	key := []byte("abcdef0123456789")
	writeV2DatFixture(t, filepath.Join(attach, "2026-12", strings.Repeat("b1", 16)+".dat"), key, "jpg")
	// 32-char hex run whose first 16 ASCII bytes are the key.
	run := string(key) + strings.Repeat("f", 16)
	res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{
		reader: &fakeRegionReader{chunks: [][]byte{[]byte("xx" + run + "yy")}},
	})
	if err != nil || !res.OK || string(res.Key) != string(key) {
		t.Fatalf("32-hex prefix scan = %+v err=%v", res, err)
	}
}

func TestScanImageKeyEnforcesCaps(t *testing.T) {
	attach := t.TempDir()
	key := []byte("0123456789abcdef")
	writeV2DatFixture(t, filepath.Join(attach, "2026-12", strings.Repeat("c1", 16)+".dat"), key, "jpg")

	t.Run("byte cap", func(t *testing.T) {
		filler := strings.Repeat("z", 200)
		reader := &fakeRegionReader{chunks: [][]byte{[]byte(filler + string(key))}}
		res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{
			MaxScanBytes: 64,
			reader:       reader,
		})
		if err != nil {
			t.Fatalf("ScanImageKey: %v", err)
		}
		if reader.maxSeen != 64 {
			t.Fatalf("reader maxBytes = %d, want 64", reader.maxSeen)
		}
		if res.BytesScanned > 64 || res.OK {
			t.Fatalf("byte cap not enforced: %+v", res)
		}
	})

	t.Run("candidate cap", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i < 20; i++ {
			fmt.Fprintf(&b, "%016x ", i+1)
		}
		reader := &fakeRegionReader{chunks: [][]byte{
			[]byte(b.String()),
			[]byte("later " + string(key) + " tail"),
		}}
		res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{
			MaxCandidates: 3,
			reader:        reader,
		})
		if err != nil {
			t.Fatalf("ScanImageKey: %v", err)
		}
		if res.CandidatesTested != 3 {
			t.Fatalf("CandidatesTested = %d, want 3", res.CandidatesTested)
		}
		if res.OK || !reader.stopped || reader.regions != 1 {
			t.Fatalf("candidate cap did not stop scan early: res=%+v reader=%+v", res, reader)
		}
	})

	t.Run("context canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		reader := &fakeRegionReader{chunks: [][]byte{[]byte(string(key))}}
		_, err := ScanImageKey(ctx, attach, ImageScanOptions{reader: reader})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled scan error = %v", err)
		}
	})
}

func TestOpenProcessMemoryRootGuard(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("root guard only applies to darwin")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if _, err := openProcessMemory(context.Background(), os.Getpid()); !errors.Is(err, ErrNotRoot) {
		t.Fatalf("expected ErrNotRoot, got %v", err)
	}
}

func TestScanImageKeySupportsAlnum16RawHexAndUTF16(t *testing.T) {
	t.Run("alnum16 key", func(t *testing.T) {
		attach := t.TempDir()
		key := []byte("k9m2p4q7x1z8r3t5")
		writeV2DatFixture(t, filepath.Join(attach, "t", "2026-12", "Img", strings.Repeat("a", 32)+".dat"), key, "jpg")
		reader := &fakeRegionReader{chunks: [][]byte{[]byte("junk " + string(key) + " tail")}}
		res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{reader: reader})
		if err != nil || !res.OK || string(res.Key) != string(key) {
			t.Fatalf("alnum16 scan failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("raw16 decoded from 32-hex", func(t *testing.T) {
		attach := t.TempDir()
		rawKey := []byte{0x10, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01}
		hex32 := "102233445566778899aabbccddeeff01"
		writeV2DatFixture(t, filepath.Join(attach, "t", "2026-12", "Img", strings.Repeat("b", 32)+".dat"), rawKey, "jpg")
		reader := &fakeRegionReader{chunks: [][]byte{[]byte("buf:" + hex32 + "\x00")}}
		res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{reader: reader})
		if err != nil || !res.OK || !bytes.Equal(res.Key, rawKey) {
			t.Fatalf("raw16 scan failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("utf16le 32-hex key", func(t *testing.T) {
		attach := t.TempDir()
		key := []byte("0123456789abcdef")
		writeV2DatFixture(t, filepath.Join(attach, "t", "2026-12", "Img", strings.Repeat("c", 32)+".dat"), key, "png")
		full32 := "0123456789abcdef9988776655443322"
		utf16 := make([]byte, 0, len(full32)*2+4)
		utf16 = append(utf16, 0xff, 0xfe)
		for i := 0; i < len(full32); i++ {
			utf16 = append(utf16, full32[i], 0x00)
		}
		utf16 = append(utf16, 0x00, 0x00)
		reader := &fakeRegionReader{chunks: [][]byte{utf16}}
		res, err := ScanImageKey(context.Background(), attach, ImageScanOptions{reader: reader})
		if err != nil || !res.OK || !bytes.Equal(res.Key, key) {
			t.Fatalf("utf16le scan failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("wxgf magic recognized", func(t *testing.T) {
		if !hasImageMagicPrefix([]byte("wxgf000011112222")) {
			t.Fatal("wxgf magic must be recognized")
		}
	})
}
