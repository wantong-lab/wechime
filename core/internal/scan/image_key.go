package scan

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wx-todo-studio/core/internal/wechat"
)

const (
	imageKeyTemplateLimit     = 3
	imageKeyWalkLimit         = 3000
	imageKeyHeaderSize        = 15
	imageKeySize              = 16
	imageKeySampleBytes       = imageKeyHeaderSize + imageKeySize
	imageKeyOverlapBytes      = 64
	defaultImageMaxCandidates = 2_000_000
)

// ErrNoV2ImageTemplates indicates no V2 WeChat .dat image template could be
// sampled under the account's attach directory.
var ErrNoV2ImageTemplates = errors.New("scan: no V2 .dat image templates found under WeChat attach directory")

// memoryRegionReader streams readable process memory chunks without exposing
// write access. Production uses the root-gated Darwin Mach reader; tests may
// inject a fake implementation on any OS.
type memoryRegionReader interface {
	readRegions(ctx context.Context, maxBytes int64, onChunk func(chunk []byte) bool) (regions int, scanned int64, err error)
}

// ImageScanOptions configures a read-only V2 image AES key memory scan.
// Zero values use the package defaults (maxScanBytes / maxCandidates).
type ImageScanOptions struct {
	PID           int
	MaxScanBytes  int64
	MaxCandidates int
	// reader is an optional test hook; nil uses openProcessMemory(ctx, PID).
	reader memoryRegionReader
}

type imageKeyTemplate [imageKeySize]byte
type imageKeyCandidate [imageKeySize]byte

// ImageKeyScanResult summarizes a V2 image AES key scan. Key is never
// serialized to JSON or included in String()/errors.
type ImageKeyScanResult struct {
	OK                bool   `json:"ok"`
	Message           string `json:"message"`
	Key               []byte `json:"-"`
	RegionsScanned    int    `json:"regions_scanned"`
	BytesScanned      int64  `json:"bytes_scanned"`
	TemplatesVerified int    `json:"templates_verified"`
	CandidatesTested  int    `json:"candidates_tested"`
	ElapsedMS         int64  `json:"elapsed_ms"`
}

// String returns a sanitized summary that never includes key material.
func (r ImageKeyScanResult) String() string {
	return fmt.Sprintf(
		"image key scan: ok=%t templates=%d regions=%d bytes=%d candidates=%d elapsed_ms=%d",
		r.OK, r.TemplatesVerified, r.RegionsScanned, r.BytesScanned, r.CandidatesTested, r.ElapsedMS,
	)
}

// ScanImageKey samples up to three real V2 .dat image templates under
// attachDir, reads WeChat process memory read-only, and verifies candidate
// 16-byte ASCII keys with AES-128-ECB against ALL sampled templates. Every
// template must decrypt to a valid JPEG/PNG/WebP/GIF magic prefix. The
// underlying reader is root-gated on macOS; tests inject a reader through
// ImageScanOptions to run without root on any OS.
func ScanImageKey(ctx context.Context, attachDir string, opts ImageScanOptions) (*ImageKeyScanResult, error) {
	t0 := time.Now()
	res := &ImageKeyScanResult{}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		res.Message = "scan canceled"
		res.ElapsedMS = time.Since(t0).Milliseconds()
		return res, err
	}
	templates, confirmedJpeg, err := sampleV2ImageKeyTemplates(attachDir)
	if err != nil {
		res.Message = err.Error()
		res.ElapsedMS = time.Since(t0).Milliseconds()
		return res, err
	}

	reader := opts.reader
	if reader == nil {
		pid := opts.PID
		if pid <= 0 {
			pid, err = FindWeChatPID(ctx)
			if err != nil {
				res.Message = "WeChat.app main process not found"
				res.ElapsedMS = time.Since(t0).Milliseconds()
				return res, err
			}
		}
		reader, err = openProcessMemory(ctx, pid)
		if err != nil {
			res.Message = err.Error()
			res.ElapsedMS = time.Since(t0).Milliseconds()
			return res, err
		}
	}
	maxBytes := opts.MaxScanBytes
	if maxBytes <= 0 {
		maxBytes = int64(maxScanBytes)
	}
	maxCand := opts.MaxCandidates
	if maxCand <= 0 {
		maxCand = defaultImageMaxCandidates
	}

	scanner := imageKeyScanner{
		templates:     templates,
		confirmedJpeg: confirmedJpeg,
		maxCandidates: maxCand,
		seen:          make(map[imageKeyCandidate]struct{}, minInt(maxCand, 16384)),
	}
	var processed int64
	onChunk := func(chunk []byte) bool {
		if len(chunk) == 0 {
			return true
		}
		if processed >= maxBytes {
			return false
		}
		if int64(len(chunk)) > maxBytes-processed {
			chunk = chunk[:maxBytes-processed]
		}
		processed += int64(len(chunk))
		keepGoing := scanner.processChunk(chunk)
		if processed >= maxBytes {
			return false
		}
		return keepGoing
	}
	regions, scanned, rerr := reader.readRegions(ctx, maxBytes, onChunk)
	res.RegionsScanned = regions
	res.BytesScanned = scanned
	if processed > res.BytesScanned {
		res.BytesScanned = processed
	}
	if res.BytesScanned > maxBytes {
		res.BytesScanned = maxBytes
	}
	res.CandidatesTested = scanner.tested
	if rerr != nil {
		res.Message = "scan process memory failed"
		res.ElapsedMS = time.Since(t0).Milliseconds()
		return res, rerr
	}
	if scanner.matched && scanner.found != nil {
		res.Key = append([]byte(nil), scanner.found[:]...)
		res.OK = true
		res.TemplatesVerified = len(templates)
		res.Message = fmt.Sprintf("verified WeChat V2 image AES key against %d template(s)", len(templates))
	} else {
		res.OK = false
		res.Message = "no matching V2 image AES key found in WeChat process memory"
	}
	res.ElapsedMS = time.Since(t0).Milliseconds()
	return res, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// sampleV2ImageKeyTemplates walks attachDir (bounded to imageKeyWalkLimit
// entries) and prefers up to three distinct JPEG-confirmed V2 *_t.dat
// templates (verified via tail XOR == FF D9), falling back to any distinct V2
// .dat templates.
func sampleV2ImageKeyTemplates(attachDir string) ([]imageKeyTemplate, bool, error) {
	attachDir = strings.TrimSpace(attachDir)
	if attachDir == "" {
		return nil, false, ErrNoV2ImageTemplates
	}
	fi, err := os.Lstat(attachDir)
	if err != nil || !fi.IsDir() {
		return nil, false, ErrNoV2ImageTemplates
	}
	xorKey := wechat.DetectDefaultXorKey(attachDir)
	jpegTemplates := make([]imageKeyTemplate, 0, imageKeyTemplateLimit)
	jpegSeen := make(map[imageKeyTemplate]struct{}, imageKeyTemplateLimit)
	anyTemplates := make([]imageKeyTemplate, 0, imageKeyTemplateLimit)
	anySeen := make(map[imageKeyTemplate]struct{}, imageKeyTemplateLimit)
	visited := 0
	_ = filepath.WalkDir(attachDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		visited++
		if visited > imageKeyWalkLimit {
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		if len(jpegTemplates) >= imageKeyTemplateLimit {
			return fs.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		lowerName := strings.ToLower(d.Name())
		if !strings.HasSuffix(lowerName, ".dat") {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() || info.Size() < imageKeySampleBytes || info.Size() > wechat.MaxImageDatBytes {
			return nil
		}
		f, oerr := os.Open(path)
		if oerr != nil {
			return nil
		}
		var buf [imageKeySampleBytes]byte
		_, rerr := io.ReadFull(f, buf[:])
		var tail2 [2]byte
		var tailOK bool
		if rerr == nil && info.Size() >= imageKeySampleBytes+2 {
			if _, serr := f.ReadAt(tail2[:], info.Size()-2); serr == nil {
				tailOK = true
			}
		}
		_ = f.Close()
		if rerr != nil {
			return nil
		}
		if !bytes.Equal(buf[:len(wechat.SIG_V2)], wechat.SIG_V2) {
			return nil
		}
		aesSize := binary.LittleEndian.Uint32(buf[6:10])
		xorSize := binary.LittleEndian.Uint32(buf[10:14])
		if aesSize < imageKeySize {
			return nil
		}
		var tpl imageKeyTemplate
		copy(tpl[:], buf[imageKeyHeaderSize:imageKeySampleBytes])
		if len(anyTemplates) < imageKeyTemplateLimit {
			if _, dup := anySeen[tpl]; !dup {
				anySeen[tpl] = struct{}{}
				anyTemplates = append(anyTemplates, tpl)
			}
		}
		isThumbOrAnyJpeg := tailOK && xorSize >= 2 && (tail2[0]^xorKey) == 0xFF && (tail2[1]^xorKey) == 0xD9
		if isThumbOrAnyJpeg && strings.HasSuffix(lowerName, "_t.dat") {
			if _, dup := jpegSeen[tpl]; !dup {
				jpegSeen[tpl] = struct{}{}
				jpegTemplates = append(jpegTemplates, tpl)
				if len(jpegTemplates) >= imageKeyTemplateLimit {
					return fs.SkipAll
				}
			}
		} else if isThumbOrAnyJpeg && len(jpegTemplates) < imageKeyTemplateLimit {
			if _, dup := jpegSeen[tpl]; !dup {
				jpegSeen[tpl] = struct{}{}
				jpegTemplates = append(jpegTemplates, tpl)
			}
		}
		return nil
	})
	if len(jpegTemplates) > 0 {
		return jpegTemplates, true, nil
	}
	if len(anyTemplates) > 0 {
		return anyTemplates, false, nil
	}
	return nil, false, ErrNoV2ImageTemplates
}

type imageKeyScanner struct {
	templates     []imageKeyTemplate
	confirmedJpeg bool
	maxCandidates int
	seen          map[imageKeyCandidate]struct{}
	overlap       []byte
	tested        int
	found         *imageKeyCandidate
	matched       bool
}

func (sc *imageKeyScanner) done() bool {
	return sc.matched || sc.tested >= sc.maxCandidates
}

func (sc *imageKeyScanner) processChunk(chunk []byte) bool {
	if len(chunk) == 0 || sc.done() {
		return !sc.done()
	}
	var data []byte
	if len(sc.overlap) > 0 {
		data = make([]byte, 0, len(sc.overlap)+len(chunk))
		data = append(data, sc.overlap...)
		data = append(data, chunk...)
		sc.overlap = sc.overlap[:0]
	} else {
		data = chunk
	}
	sc.processRuns(data)
	if sc.done() {
		return false
	}
	sc.processUTF16Hex32(data)
	if sc.done() {
		return false
	}
	// Preserve a short trailing tail so a 16/32-byte key (or UTF-16LE key)
	// split across memory chunks is still reconstructed on the next chunk.
	if len(data) > imageKeyOverlapBytes {
		sc.overlap = append(sc.overlap, data[len(data)-imageKeyOverlapBytes:]...)
	} else {
		sc.overlap = append(sc.overlap, data...)
	}
	return true
}

func (sc *imageKeyScanner) processRuns(data []byte) {
	sc.processHexRuns(data)
	if sc.done() {
		return
	}
	sc.processAlnum16Runs(data)
}

func (sc *imageKeyScanner) processHexRuns(data []byte) {
	n := len(data)
	for i := 0; i < n; {
		if !isHexASCII(data[i]) {
			i++
			continue
		}
		start := i
		for i < n && isHexASCII(data[i]) {
			i++
		}
		runLen := i - start
		token := data[start:i]
		switch runLen {
		case 32:
			sc.testCandidate(token[:imageKeySize])
			if sc.done() {
				return
			}
			var raw [imageKeySize]byte
			if _, err := hex.Decode(raw[:], token); err == nil {
				sc.testCandidate(raw[:])
				if sc.done() {
					return
				}
			}
		case imageKeySize:
			sc.testCandidate(token)
			if sc.done() {
				return
			}
		}
	}
}

func (sc *imageKeyScanner) processAlnum16Runs(data []byte) {
	n := len(data)
	for i := 0; i < n; {
		if !isAlnumASCII(data[i]) {
			i++
			continue
		}
		start := i
		allLowerAlnum := true
		for i < n && isAlnumASCII(data[i]) {
			if !isLowerAlnumASCII(data[i]) {
				allLowerAlnum = false
			}
			i++
		}
		if i-start == imageKeySize && allLowerAlnum {
			sc.testCandidate(data[start:i])
			if sc.done() {
				return
			}
		}
	}
}

func (sc *imageKeyScanner) processUTF16Hex32(data []byte) {
	const utf16Len = 64
	n := len(data)
	if n < utf16Len {
		return
	}
	var ascii [32]byte
	var raw [imageKeySize]byte
	for i := 0; i+utf16Len <= n; i++ {
		if data[i+1] != 0 || !isHexASCII(data[i]) {
			continue
		}
		ok := true
		for j := 0; j < 32; j++ {
			b := data[i+j*2]
			if data[i+j*2+1] != 0 || !isHexASCII(b) {
				ok = false
				break
			}
			ascii[j] = b
		}
		if !ok {
			continue
		}
		sc.testCandidate(ascii[:imageKeySize])
		if sc.done() {
			return
		}
		if _, err := hex.Decode(raw[:], ascii[:]); err == nil {
			sc.testCandidate(raw[:])
			if sc.done() {
				return
			}
		}
		i += utf16Len - 1
	}
}

func (sc *imageKeyScanner) testCandidate(raw []byte) {
	if len(raw) < imageKeySize || sc.done() {
		return
	}
	var cand imageKeyCandidate
	copy(cand[:], raw[:imageKeySize])
	if _, dup := sc.seen[cand]; dup {
		return
	}
	if sc.tested >= sc.maxCandidates {
		return
	}
	sc.seen[cand] = struct{}{}
	sc.tested++
	if verifyImageKeyCandidate(cand[:], sc.templates, sc.confirmedJpeg) {
		c := cand
		sc.found = &c
		sc.matched = true
	}
}

func isHexASCII(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isLowerAlnumASCII(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z')
}

func isAlnumASCII(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// verifyImageKeyCandidate checks key (exactly 16 bytes) against ALL sampled V2
// templates; every template must decrypt to a valid image magic prefix.
func verifyImageKeyCandidate(key []byte, templates []imageKeyTemplate, confirmedJpeg bool) bool {
	if len(key) != imageKeySize || len(templates) == 0 {
		return false
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return false
	}
	var plain [16]byte
	for i := range templates {
		block.Decrypt(plain[:], templates[i][:])
		if confirmedJpeg {
			if !hasJPEGMagicPrefix(plain[:]) {
				return false
			}
		} else if !hasImageMagicPrefix(plain[:]) {
			return false
		}
	}
	return true
}

func hasJPEGMagicPrefix(b []byte) bool {
	if len(b) >= 4 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF {
		m := b[3]
		return (m >= 0xE0 && m <= 0xEF) || m == 0xDB || m == 0xC0 || m == 0xC2 || m == 0xFE
	}
	return false
}

func hasImageMagicPrefix(b []byte) bool {
	if hasJPEGMagicPrefix(b) {
		return true
	}
	if len(b) >= 4 && bytes.Equal(b[:4], []byte{0x89, 'P', 'N', 'G'}) {
		return true
	}
	if len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")) {
		return true
	}
	if len(b) >= 4 && bytes.Equal(b[:4], []byte("GIF8")) {
		return true
	}
	if len(b) >= 4 && bytes.Equal(b[:4], []byte("wxgf")) {
		return true
	}
	if len(b) >= 2 && b[0] == 'B' && b[1] == 'M' {
		return true
	}
	return false
}
