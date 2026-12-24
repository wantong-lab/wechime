// Package scan implements the standalone, root-only, strictly read-only
// macOS WeChat 4.x memory key scanner. Only cmd/key-helper invokes it; the
// core-daemon never reads process memory.
package scan

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wx-todo-studio/core/internal/wechat"
)

const (
	chunkSize     = 8 * 1024 * 1024
	maxScanBytes  = 12 * 1024 * 1024 * 1024
	maxCandidates = 4096
)

// WCDBConfigXORMask is the 32-byte XOR mask obfuscating WCDB Config.Cipher blobs.
var WCDBConfigXORMask = []byte{
	0xd2, 0xc7, 0x44, 0x24, 0x58, 0x02, 0x00, 0x00,
	0x00, 0x48, 0x89, 0x44, 0x24, 0x50, 0x48, 0x8b,
	0x45, 0x00, 0x48, 0x84, 0x4c, 0x24, 0x48, 0x48,
	0x89, 0x44, 0x25, 0x40, 0x48, 0x58, 0x4c, 0x24,
}

var (
	plainKeyRe   = regexp.MustCompile(`[xX]'([0-9a-fA-F]{64,192})'`)
	hexRunRe     = regexp.MustCompile(`[0-9a-fA-F]{64,192}`)
	wechatMainRe = `/Applications/WeChat\.app/Contents/MacOS/WeChat$`
)

const hexDigits = "0123456789abcdefABCDEF"

func isHexByte(b byte) bool {
	for i := 0; i < len(hexDigits); i++ {
		if hexDigits[i] == b {
			return true
		}
	}
	return false
}

type xorStats struct {
	XORHits int
}

func hexPrefixed(data []byte, pos, align, n int) bool {
	if pos < 0 || pos+2+n > len(data) {
		return false
	}
	for j := 0; j < n; j++ {
		b := data[pos+2+j] ^ WCDBConfigXORMask[(align+2+j)%32]
		if !isHexByte(b) {
			return false
		}
	}
	return true
}

func decodeAt(data []byte, pos, align, n int) []byte {
	if pos < 0 || pos >= len(data) {
		return nil
	}
	if pos+n > len(data) {
		n = len(data) - pos
	}
	out := make([]byte, n)
	for j := 0; j < n; j++ {
		out[j] = data[pos+j] ^ WCDBConfigXORMask[(align+j)%32]
	}
	return out
}

func addHexRuns(raw []byte, candidates map[string]struct{}) {
	for _, run := range hexRunRe.FindAll(raw, -1) {
		if len(run) > 64 {
			run = run[:64]
		}
		if len(run) == 64 {
			candidates[strings.ToLower(string(run))] = struct{}{}
		}
	}
}

// collectCandidatesFromChunk extracts candidate 64-hex keys from a memory
// chunk using both literal x'<hex>' matches and XOR-masked WCDB config blobs.
func collectCandidatesFromChunk(chunk []byte, candidates map[string]struct{}, stats *xorStats) {
	if len(chunk) == 0 {
		return
	}
	// Literal SQLCipher raw-key literals.
	for _, m := range plainKeyRe.FindAllSubmatch(chunk, -1) {
		if len(m) < 2 {
			continue
		}
		addHexRuns(m[1], candidates)
		if len(candidates) >= maxCandidates {
			return
		}
	}
	// XOR-masked WCDB Cipher config blobs at 4-byte alignments.
	for align := 0; align < 32; align += 4 {
		for _, ch := range []byte{'x', 'X'} {
			pat := []byte{ch ^ WCDBConfigXORMask[align], 0x27 ^ WCDBConfigXORMask[(align+1)%32]}
			pos := 0
			for {
				idx := bytes.Index(chunk[pos:], pat)
				if idx < 0 {
					break
				}
				abs := pos + idx
				stats.XORHits++
				if hexPrefixed(chunk, abs, align, 8) {
					decoded := decodeAt(chunk, abs, align, 220)
					if m := plainKeyRe.FindSubmatch(decoded); len(m) >= 2 {
						addHexRuns(m[1], candidates)
					}
				}
				pos = abs + 1
				if len(candidates) >= maxCandidates {
					return
				}
			}
		}
	}
}

// ScanOptions configures a memory scan.
type ScanOptions struct {
	Wxid       string
	WeChatRoot string
	PID        int
}

// ScanResult summarizes a memory scan. Keys is never serialized to JSON.
type ScanResult struct {
	OK           bool              `json:"ok"`
	Message      string            `json:"message"`
	Wxid         string            `json:"wxid,omitempty"`
	Keys         map[string]string `json:"-"`
	KeysFound    int               `json:"keys_found"`
	TotalDBs     int               `json:"total_dbs"`
	Regions      int               `json:"regions"`
	ScannedBytes int64             `json:"scanned_bytes"`
	Candidates   int               `json:"candidates"`
	XORHits      int               `json:"xor_hits"`
	ElapsedMS    int64             `json:"elapsed_ms"`
	Details      []string          `json:"details,omitempty"`
}

// ErrNotRoot is returned when memory scanning is attempted without root.
var ErrNotRoot = errors.New("scan: root privileges are required for read-only memory scanning")

// pgrepBinary uses an absolute path because scan may run under sudo as root;
// resolving via PATH would execute untrusted directories as root.
var pgrepBinary = "/usr/bin/pgrep"

// FindWeChatPID locates the running WeChat main process.
func FindWeChatPID(ctx context.Context) (int, error) {
	cmd := exec.CommandContext(ctx, pgrepBinary, "-f", wechatMainRe)
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errors.New("scan: WeChat.app main process not found (start WeChat first)")
	}
	var pids []int
	for _, field := range strings.Fields(string(out)) {
		if n, err := strconv.Atoi(field); err == nil && n > 0 {
			pids = append(pids, n)
		}
	}
	if len(pids) == 0 {
		return 0, errors.New("scan: WeChat.app main process not found")
	}
	sort.Ints(pids)
	return pids[0], nil
}

// Scan scans the running WeChat process memory read-only for database keys,
// validates every candidate against real page 1 of the account's core DBs and
// returns verified keys for the caller to persist. It requires root and SIP
// disabled; it never writes to the target process or files.
func Scan(ctx context.Context, opts ScanOptions) (ScanResult, error) {
	t0 := time.Now()
	res := ScanResult{Keys: map[string]string{}}
	if os.Geteuid() != 0 {
		res.Message = ErrNotRoot.Error()
		return res, ErrNotRoot
	}
	acc, err := wechat.PickAccount(opts.WeChatRoot, opts.Wxid)
	if err != nil {
		res.Message = "WeChat account data directory not found"
		return res, err
	}
	res.Wxid = acc.Wxid
	dbs, err := wechat.ListCoreDBs(acc.DBStorageDir)
	if err != nil {
		res.Message = "failed to list WeChat core databases"
		return res, err
	}
	if len(dbs) == 0 {
		res.Message = "no core encrypted WeChat databases found"
		return res, errors.New("scan: no core databases")
	}
	pages := map[string][]byte{}
	for _, db := range dbs {
		f, err := os.Open(db.Path)
		if err != nil {
			continue
		}
		page1 := make([]byte, wechat.PageSize)
		_, rerr := io.ReadFull(f, page1)
		_ = f.Close()
		if rerr == nil {
			pages[db.Rel] = page1
		}
	}
	res.TotalDBs = len(pages)
	if res.TotalDBs == 0 {
		res.Message = "no readable page 1 from core databases"
		return res, errors.New("scan: no readable databases")
	}
	pid := opts.PID
	if pid <= 0 {
		pid, err = FindWeChatPID(ctx)
		if err != nil {
			res.Message = err.Error()
			return res, err
		}
	}
	candidates := map[string]struct{}{}
	stats := xorStats{}
	regions, scanned, err := scanProcessMemory(ctx, pid, chunkSize, maxScanBytes, func(chunk []byte) bool {
		collectCandidatesFromChunk(chunk, candidates, &stats)
		return len(candidates) < maxCandidates
	})
	res.Regions = regions
	res.ScannedBytes = scanned
	res.Candidates = len(candidates)
	res.XORHits = stats.XORHits
	if err != nil {
		res.Message = err.Error()
		res.ElapsedMS = time.Since(t0).Milliseconds()
		return res, err
	}

	type candKey struct {
		hex string
		raw []byte
	}
	candList := make([]candKey, 0, len(candidates))
	for c := range candidates {
		b, derr := hex.DecodeString(c)
		if derr == nil && len(b) == wechat.RawKeySize {
			candList = append(candList, candKey{hex: c, raw: b})
		}
	}
	sort.Slice(candList, func(i, j int) bool { return candList[i].hex < candList[j].hex })
	rels := make([]string, 0, len(pages))
	for rel := range pages {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		page1 := pages[rel]
		for _, ck := range candList {
			if wechat.VerifyPage1(ck.raw, page1) {
				res.Keys[rel] = ck.hex
				break
			}
		}
	}
	res.KeysFound = len(res.Keys)
	res.ElapsedMS = time.Since(t0).Milliseconds()
	if res.KeysFound > 0 {
		res.OK = true
		res.Message = fmt.Sprintf("verified %d/%d database key(s) from WeChat process memory", res.KeysFound, res.TotalDBs)
	} else {
		res.OK = false
		res.Message = "no matching database keys found (WeChat may have rotated keys or memory layout changed)"
	}
	return res, nil
}
