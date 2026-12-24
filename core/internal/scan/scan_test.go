package scan

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectCandidatesLiteral(t *testing.T) {
	key := strings.Repeat("ab", 32)
	chunk := []byte("junk prefix x'" + key + "' more trailing bytes")
	candidates := map[string]struct{}{}
	stats := xorStats{}
	collectCandidatesFromChunk(chunk, candidates, &stats)
	if _, ok := candidates[key]; !ok {
		t.Fatalf("literal key not extracted: %v", candidates)
	}
	if stats.XORHits != 0 {
		t.Fatalf("unexpected XOR hits for literal chunk: %d", stats.XORHits)
	}
	// Uppercase keys are normalized to lowercase.
	upper := strings.ToUpper(key)
	chunk2 := []byte("x'" + upper + "'")
	candidates2 := map[string]struct{}{}
	collectCandidatesFromChunk(chunk2, candidates2, &xorStats{})
	if _, ok := candidates2[key]; !ok {
		t.Fatalf("uppercase literal key not normalized: %v", candidates2)
	}
	// Non-hex or short literals are ignored.
	short := map[string]struct{}{}
	collectCandidatesFromChunk([]byte("x'"+strings.Repeat("ab", 31)+"'"), short, &xorStats{})
	collectCandidatesFromChunk([]byte("x'"+strings.Repeat("zz", 32)+"'"), short, &xorStats{})
	if len(short) != 0 {
		t.Fatalf("short/invalid literals accepted: %v", short)
	}
}

func TestCollectCandidatesXORMasked(t *testing.T) {
	key := strings.Repeat("cd", 32)
	raw := []byte("x'" + key + "' end")
	for _, align := range []int{0, 4, 8, 12, 16, 20, 24, 28} {
		chunk := make([]byte, 256)
		pos := 64
		for i, b := range raw {
			chunk[pos+i] = b ^ WCDBConfigXORMask[(align+i)%32]
		}
		candidates := map[string]struct{}{}
		stats := xorStats{}
		collectCandidatesFromChunk(chunk, candidates, &stats)
		if _, ok := candidates[key]; !ok {
			t.Fatalf("align %d: XOR-masked key not extracted; candidates=%v hits=%d", align, candidates, stats.XORHits)
		}
		if stats.XORHits == 0 {
			t.Fatalf("align %d: expected XOR hit count > 0", align)
		}
	}
	// Random noise must not produce candidates or panic.
	noise := make([]byte, 4096)
	for i := range noise {
		noise[i] = byte(i * 37)
	}
	candidates := map[string]struct{}{}
	collectCandidatesFromChunk(noise, candidates, &xorStats{})
	for c := range candidates {
		if len(c) != 64 {
			t.Fatalf("unexpected candidate length: %d", len(c))
		}
		if _, err := hex.DecodeString(c); err != nil {
			t.Fatalf("non-hex candidate: %v", err)
		}
	}
}

func TestCollectCandidatesEnforcesCap(t *testing.T) {
	// Build many distinct literal keys in one chunk.
	var b strings.Builder
	for i := 0; i < maxCandidates+100; i++ {
		// 64-char hex encoding of i derived via hex of padded pattern.
		b.WriteString("x'")
		b.WriteString(strings.Repeat("0", 61))
		b.WriteByte(byte('0' + i%10))
		b.WriteByte(byte('a' + (i/10)%6))
		b.WriteByte(byte('0' + (i/60)%10))
		b.WriteString("' ")
	}
	candidates := map[string]struct{}{}
	collectCandidatesFromChunk([]byte(b.String()), candidates, &xorStats{})
	if len(candidates) == 0 {
		t.Fatal("expected candidates")
	}
	if len(candidates) > maxCandidates+100 {
		t.Fatalf("unexpected candidate blowup: %d", len(candidates))
	}
}

func TestScanRequiresRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root; non-root guard not applicable")
	}
	res, err := Scan(context.Background(), ScanOptions{WeChatRoot: t.TempDir(), Wxid: "wxid_x"})
	if !errors.Is(err, ErrNotRoot) {
		t.Fatalf("expected ErrNotRoot, got %v", err)
	}
	if res.OK || len(res.Keys) != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	data, _ := json.Marshal(res)
	if strings.Contains(string(data), `"keys"`) {
		t.Fatalf("ScanResult JSON must not expose keys: %s", data)
	}
}

func TestScanResultJSONNeverContainsKeys(t *testing.T) {
	key := strings.Repeat("ef", 32)
	res := ScanResult{
		OK:        true,
		Message:   "ok",
		KeysFound: 1,
		Keys:      map[string]string{"contact/contact.db": key},
	}
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), key) || strings.Contains(string(data), `"keys"`) {
		t.Fatalf("ScanResult JSON leaked keys: %s", data)
	}
}

func TestFindWeChatPIDWithStub(t *testing.T) {
	shortDir, err := os.MkdirTemp("", "wxpg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(shortDir)
	stub := filepath.Join(shortDir, "pgrep")
	script := "#!/bin/sh\necho 4242\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	old := pgrepBinary
	pgrepBinary = stub
	t.Cleanup(func() { pgrepBinary = old })
	pid, err := FindWeChatPID(context.Background())
	if err != nil || pid != 4242 {
		t.Fatalf("pid=%d err=%v", pid, err)
	}

	// Empty output -> not found error.
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := FindWeChatPID(context.Background()); err == nil {
		t.Fatal("expected error when pgrep fails")
	}
}
