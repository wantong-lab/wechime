package wechat

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"wx-todo-studio/core/internal/redact"
)

// MaxAttachmentBytes bounds one WeChat attachment file read for text
// extraction. Larger files are skipped without being loaded into memory.
const MaxAttachmentBytes = 8 * 1024 * 1024

const (
	defaultAttachmentMaxRunes = 1500
	maxZipEntryBytes          = 4 * 1024 * 1024  // per-entry uncompressed cap (zip-bomb guard)
	maxZipExpandedBytes       = maxZipEntryBytes // shared decoded byte budget per attachment
	maxXMLSteps               = 1_000_000
	maxCellXMLBytes           = 64 * 1024
	maxSharedIndexBytes       = 32
	maxSharedStringBytes      = 64 * 1024
	maxRowCells               = 4096
	maxPDFTextBytes           = 1024 * 1024
	maxAttachmentMonthDirs    = 6
	maxPDFPages               = 8
	maxPDFStreams             = 40
	defaultAttachmentTimeout  = 3 * time.Second
	minAttachmentTargetRunes  = 1000
	maxAttachmentTargetRunes  = 8000
)

// Typed attachment extraction errors. They never include filesystem paths or
// key material.
var (
	ErrAttachmentNotFound    = errors.New("wechat: attachment file not found")
	ErrInvalidAttachmentName = errors.New("wechat: invalid attachment file name")
	ErrAttachmentTooLarge    = errors.New("wechat: attachment exceeds size limit")
	ErrAttachmentUnsupported = errors.New("wechat: unsupported attachment file type")
	ErrAttachmentUnreadable  = errors.New("wechat: attachment could not be read")
)

var encryptedPDFRe = regexp.MustCompile(`(?s)/Encrypt\s*(?:\d+\s+\d+\s+R|<<)`)

// validateAttachmentFileName rejects traversal components, separators, NUL
// bytes, ".." and any value that is not already a bare base name.
func validateAttachmentFileName(fileName string) error {
	if fileName == "" || fileName == "." || fileName == ".." {
		return ErrInvalidAttachmentName
	}
	if strings.ContainsAny(fileName, "/\\\x00") || strings.Contains(fileName, "..") {
		return ErrInvalidAttachmentName
	}
	if filepath.Base(fileName) != fileName {
		return ErrInvalidAttachmentName
	}
	return nil
}

// LocateAttachmentFile resolves one WeChat file attachment strictly read-only
// under <accountDir>/msg/file/<YYYY-MM>/<fileName>.
//
// When ts > 0 it checks the timestamp month plus the previous and next month
// (O(1)); when ts <= 0 it scans at most the 6 newest YYYY-MM directories.
// Targets must be non-symlink regular files with 0 < size <= 8 MiB.
func LocateAttachmentFile(accountDir, fileName string, ts int64) (string, error) {
	return LocateAttachmentFileWithSize(accountDir, fileName, ts, 0)
}

// LocateAttachmentFileWithSize behaves like LocateAttachmentFile and, when
// expectedSize > 0, rejects candidates whose on-disk size does not match the
// message's recorded FileSize so same-filename files from other groups/months
// are never mixed up.
func LocateAttachmentFileWithSize(accountDir, fileName string, ts int64, expectedSize int64) (string, error) {
	if strings.TrimSpace(accountDir) == "" {
		return "", ErrAttachmentNotFound
	}
	if err := validateAttachmentFileName(fileName); err != nil {
		return "", err
	}
	root := filepath.Join(accountDir, "msg", "file")
	var months []string
	if ts > 0 {
		t := time.Unix(ts, 0)
		first := firstOfMonth(t)
		months = []string{
			monthKey(t),
			monthKey(first.AddDate(0, -1, 0)),
			monthKey(first.AddDate(0, 1, 0)),
		}
	} else {
		entries, err := os.ReadDir(root)
		if err != nil {
			return "", ErrAttachmentNotFound
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			if monthDirRe.MatchString(ent.Name()) {
				months = append(months, ent.Name())
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(months)))
		if len(months) > maxAttachmentMonthDirs {
			months = months[:maxAttachmentMonthDirs]
		}
	}
	sawTooLarge := false
	for _, m := range months {
		candidate := filepath.Join(root, m, fileName)
		fi, err := os.Lstat(candidate)
		if err != nil {
			continue
		}
		// Reject symlinks and any non-regular target.
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		if fi.Size() <= 0 {
			continue
		}
		if fi.Size() > MaxAttachmentBytes {
			sawTooLarge = true
			continue
		}
		if expectedSize > 0 && fi.Size() != expectedSize {
			continue
		}
		return candidate, nil
	}
	if sawTooLarge {
		return "", ErrAttachmentTooLarge
	}
	return "", ErrAttachmentNotFound
}

func readAttachmentBytes(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrAttachmentNotFound
		}
		return nil, ErrAttachmentUnreadable
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		return nil, ErrAttachmentUnreadable
	}
	if fi.Size() > MaxAttachmentBytes {
		return nil, ErrAttachmentTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrAttachmentUnreadable
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxAttachmentBytes+1))
	if err != nil {
		return nil, ErrAttachmentUnreadable
	}
	if len(data) > MaxAttachmentBytes {
		return nil, ErrAttachmentTooLarge
	}
	return data, nil
}

// ExtractAttachmentText extracts plain text from one local .docx, .xlsx or
// text-based PDF attachment. It is strictly read-only, bounded in memory and
// recovers from any parser panic. Extracted text is scrubbed via redact.Scrub
// and truncated to at most maxRunes runes (default 1500). It is a
// backward-compatible wrapper enforcing a 3s per-file timeout.
func ExtractAttachmentText(path string, maxRunes int) (string, error) {
	return ExtractAttachmentTextContext(context.Background(), path, maxRunes)
}

// attachmentTargetRunes returns the raw extraction budget for a requested
// output size: 2x maxRunes, clamped to [1000, 8000] runes.
func attachmentTargetRunes(maxRunes int) int {
	if maxRunes <= 0 {
		maxRunes = defaultAttachmentMaxRunes
	}
	if maxRunes > maxAttachmentTargetRunes {
		maxRunes = maxAttachmentTargetRunes
	}
	target := maxRunes * 2
	if target < minAttachmentTargetRunes {
		target = minAttachmentTargetRunes
	}
	if target > maxAttachmentTargetRunes {
		target = maxAttachmentTargetRunes
	}
	return target
}

func wrapAttachmentContextError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrAttachmentUnreadable, err)
}

// ExtractAttachmentTextContext is ExtractAttachmentText with context
// cancellation and a bounded 3s per-file timeout (capped by the parent ctx).
// Parsers check the context before each PDF page/stream and periodically in
// DOCX/XLSX loops, and early-stop once targetRunes are collected.
func ExtractAttachmentTextContext(ctx context.Context, path string, maxRunes int) (out string, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer func() {
		if r := recover(); r != nil {
			out = ""
			err = ErrAttachmentUnreadable
		}
	}()
	if err := ctx.Err(); err != nil {
		return "", wrapAttachmentContextError(err)
	}
	if maxRunes <= 0 {
		maxRunes = defaultAttachmentMaxRunes
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	switch ext {
	case ".docx", ".xlsx", ".pdf":
	default:
		return "", ErrAttachmentUnsupported
	}
	if err := ctx.Err(); err != nil {
		return "", wrapAttachmentContextError(err)
	}
	data, rerr := readAttachmentBytes(path)
	if rerr != nil {
		return "", rerr
	}
	if err := ctx.Err(); err != nil {
		return "", wrapAttachmentContextError(err)
	}
	opCtx, cancel := context.WithTimeout(ctx, defaultAttachmentTimeout)
	defer cancel()
	targetRunes := attachmentTargetRunes(maxRunes)
	var raw string
	switch ext {
	case ".docx":
		raw, err = extractDocxText(opCtx, data, targetRunes)
	case ".xlsx":
		raw, err = extractXLSXText(opCtx, data, targetRunes)
	case ".pdf":
		raw, err = extractPDFText(opCtx, data, targetRunes)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", wrapAttachmentContextError(ctxErr)
	}
	if err != nil {
		if opCtx.Err() != nil && errors.Is(opCtx.Err(), context.DeadlineExceeded) {
			return "", wrapAttachmentContextError(context.DeadlineExceeded)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", wrapAttachmentContextError(context.DeadlineExceeded)
		}
		if errors.Is(err, context.Canceled) {
			return "", wrapAttachmentContextError(context.Canceled)
		}
		return "", err
	}
	if opCtx.Err() != nil {
		return "", wrapAttachmentContextError(context.DeadlineExceeded)
	}
	raw = normalizeExtractedText(raw)
	raw = redact.Scrub(raw)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrAttachmentUnreadable
	}
	if r := []rune(raw); len(r) > maxRunes {
		raw = strings.TrimRight(string(r[:maxRunes]), " \t\n")
	}
	return raw, nil
}

func normalizeExtractedText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			sb.WriteRune(r)
		case r == '\u00a0':
			sb.WriteByte(' ')
		case unicode.IsControl(r):
			sb.WriteByte(' ')
		default:
			sb.WriteRune(r)
		}
	}
	lines := strings.Split(sb.String(), "\n")
	cleaned := make([]string, 0, len(lines))
	blankRun := 0
	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			blankRun++
			if blankRun > 1 || len(cleaned) == 0 {
				continue
			}
			cleaned = append(cleaned, "")
			continue
		}
		blankRun = 0
		cleaned = append(cleaned, line)
	}
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	return strings.Join(cleaned, "\n")
}

// extractBudget is a shared per-file step and expanded-byte budget for one
// DOCX/XLSX extraction. Every XML/zip loop charges steps and checks ctx.Err()
// periodically so malformed inputs can never run unbounded.
type extractBudget struct {
	ctx           context.Context
	steps         int
	expandedBytes int
}

func newExtractBudget(ctx context.Context) *extractBudget {
	if ctx == nil {
		ctx = context.Background()
	}
	return &extractBudget{ctx: ctx}
}

func (b *extractBudget) tick() error {
	b.steps++
	if b.steps > maxXMLSteps {
		return ErrAttachmentUnreadable
	}
	if b.steps&0x7f == 0 {
		if err := b.ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func readZipEntryBounded(ctx context.Context, f *zip.File, limit int64, budget *extractBudget) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rc, err := f.Open()
	if err != nil {
		return nil, ErrAttachmentUnreadable
	}
	defer rc.Close()
	if budget == nil {
		budget = newExtractBudget(ctx)
	}
	buf := make([]byte, 32*1024)
	out := make([]byte, 0, 4096)
	stalls := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, rerr := rc.Read(buf)
		if n > 0 {
			stalls = 0
			if int64(len(out))+int64(n) > limit {
				return nil, ErrAttachmentUnreadable
			}
			if budget.expandedBytes+n > maxZipExpandedBytes {
				return nil, ErrAttachmentUnreadable
			}
			budget.expandedBytes += n
			out = append(out, buf[:n]...)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, ErrAttachmentUnreadable
		}
		if n == 0 {
			stalls++
			if stalls > 4 {
				return nil, ErrAttachmentUnreadable
			}
		}
	}
	return out, nil
}

func findZipFile(zr *zip.Reader, name string) *zip.File {
	for _, f := range zr.File {
		if strings.EqualFold(strings.TrimPrefix(f.Name, "/"), name) {
			return f
		}
	}
	return nil
}

func extractDocxText(ctx context.Context, data []byte, targetRunes int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	budget := newExtractBudget(ctx)
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", ErrAttachmentUnreadable
	}
	doc := findZipFile(zr, "word/document.xml")
	if doc == nil {
		return "", ErrAttachmentUnreadable
	}
	xmlData, err := readZipEntryBounded(ctx, doc, maxZipEntryBytes, budget)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	dec := xml.NewDecoder(bytes.NewReader(xmlData))
	var b strings.Builder
	inText := false
	collected := 0
	for {
		if err := budget.tick(); err != nil {
			return "", err
		}
		tok, terr := dec.Token()
		if terr != nil {
			if errors.Is(terr, io.EOF) {
				break
			}
			// Truncated trailing XML: keep whatever text was decoded safely.
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab":
				if b.Len() < maxZipEntryBytes {
					b.WriteByte('\t')
				}
			case "br", "cr":
				if b.Len() < maxZipEntryBytes {
					b.WriteByte('\n')
				}
			}
		case xml.CharData:
			if inText {
				if room := maxZipEntryBytes - b.Len(); room > 0 {
					if len(t) > room {
						t = t[:room]
					}
					b.Write(t)
					collected += utf8.RuneCount(t)
				}
				if targetRunes > 0 && collected >= targetRunes {
					return b.String(), nil
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				if b.Len() < maxZipEntryBytes {
					b.WriteByte('\n')
				}
			case "tr":
				if b.Len() < maxZipEntryBytes {
					b.WriteByte('\n')
				}
			case "tc":
				if b.Len() < maxZipEntryBytes {
					b.WriteByte('\t')
				}
			}
		}
		if b.Len() > maxZipEntryBytes {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return b.String(), nil
}

func parseSharedStrings(ctx context.Context, xmlData []byte, budgetArg ...*extractBudget) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var budget *extractBudget
	if len(budgetArg) > 0 {
		budget = budgetArg[0]
	}
	if budget == nil {
		budget = newExtractBudget(ctx)
	}
	var out []string
	dec := xml.NewDecoder(bytes.NewReader(xmlData))
	var current strings.Builder
	inSI := false
	inText := false
	for {
		if err := budget.tick(); err != nil {
			return nil, err
		}
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				current.Reset()
			case "t":
				inText = true
			}
		case xml.CharData:
			if inSI && inText {
				if room := maxSharedStringBytes - current.Len(); room > 0 {
					if len(t) > room {
						t = t[:room]
					}
					current.Write(t)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "si":
				inSI = false
				out = append(out, current.String())
				if len(out) >= 200000 {
					return out, nil
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func truncateStringRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func parseWorksheetRows(ctx context.Context, xmlData []byte, shared []string, maxRunes int, budgetArg ...*extractBudget) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var budget *extractBudget
	if len(budgetArg) > 0 {
		budget = budgetArg[0]
	}
	if budget == nil {
		budget = newExtractBudget(ctx)
	}
	limitRunes := maxRunes
	if limitRunes <= 0 {
		limitRunes = maxAttachmentTargetRunes
	}
	var rows []string
	dec := xml.NewDecoder(bytes.NewReader(xmlData))
	rowCells := make([]string, 0, 8)
	var cell strings.Builder
	cellType := ""
	cellRunes := 0
	inValue := false
	inInlineText := false
	totalRunes := 0
	rowRunes := 0
	for {
		if err := budget.tick(); err != nil {
			return nil, err
		}
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				rowCells = rowCells[:0]
				rowRunes = 0
			case "c":
				cell.Reset()
				cellType = ""
				cellRunes = 0
				for _, attr := range t.Attr {
					if attr.Name.Local == "t" {
						cellType = attr.Value
					}
				}
			case "v":
				inValue = true
			case "t":
				if cellType == "inlineStr" || inInlineText {
					inInlineText = true
				}
			}
		case xml.CharData:
			if inValue || inInlineText {
				if cellType == "s" {
					// Shared-string cells contain only a numeric index in <v>;
					// never truncate the raw digits with the output rune budget,
					// or the last cell would resolve the wrong shared string.
					if chunk := t; cell.Len() < maxSharedIndexBytes {
						if room := maxSharedIndexBytes - cell.Len(); len(chunk) > room {
							chunk = chunk[:room]
						}
						if len(chunk) > 0 {
							cell.Write(chunk)
						}
					}
					break
				}
				rem := limitRunes - totalRunes - rowRunes
				if rem < 0 {
					rem = 0
				}
				room := maxCellXMLBytes - cell.Len()
				allowedRunes := rem - cellRunes
				if room > 0 && allowedRunes > 0 {
					chunk := t
					if utf8.RuneCount(chunk) > allowedRunes {
						chunk = []byte(truncateStringRunes(string(chunk), allowedRunes))
					}
					if len(chunk) > room {
						chunk = chunk[:room]
					}
					if len(chunk) > 0 {
						cell.Write(chunk)
						cellRunes += utf8.RuneCount(chunk)
					}
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inValue = false
			case "t":
				inInlineText = false
			case "c":
				value := cell.String()
				if cellType == "s" {
					if idx, perr := strconv.Atoi(strings.TrimSpace(value)); perr == nil && idx >= 0 && idx < len(shared) {
						value = shared[idx]
					} else {
						value = ""
					}
				}
				// Enforce per-cell expanded byte/rune limits before the cell can
				// enter the row or reach strings.Join, so shared-string references
				// can never amplify one row into gigabytes.
				if len(value) > maxCellXMLBytes {
					value = value[:maxCellXMLBytes]
				}
				rowRem := limitRunes - totalRunes - rowRunes
				if rowRem <= 0 {
					value = ""
				} else if utf8.RuneCountInString(value) > rowRem {
					value = truncateStringRunes(value, rowRem)
				}
				if value != "" && len(rowCells) < maxRowCells {
					rowCells = append(rowCells, value)
					rowRunes += utf8.RuneCountInString(value) + 1
				}
				cell.Reset()
				cellRunes = 0
				inValue = false
				inInlineText = false
			case "row":
				line := strings.TrimRight(strings.Join(rowCells, "\t"), " \t")
				if strings.TrimSpace(line) != "" {
					rows = append(rows, line)
					totalRunes += utf8.RuneCountInString(line) + 1
					if totalRunes >= limitRunes {
						return rows, nil
					}
				}
				rowCells = rowCells[:0]
				rowRunes = 0
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func extractXLSXText(ctx context.Context, data []byte, targetRunes int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	budget := newExtractBudget(ctx)
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", ErrAttachmentUnreadable
	}
	var shared []string
	if ss := findZipFile(zr, "xl/sharedStrings.xml"); ss != nil {
		xmlData, rerr := readZipEntryBounded(ctx, ss, maxZipEntryBytes, budget)
		if rerr != nil {
			return "", rerr
		}
		shared, err = parseSharedStrings(ctx, xmlData, budget)
		if err != nil {
			return "", err
		}
	}
	var lines []string
	totalRunes := 0
	for _, name := range []string{
		"xl/worksheets/sheet1.xml",
		"xl/worksheets/sheet2.xml",
		"xl/worksheets/sheet3.xml",
	} {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if targetRunes > 0 && totalRunes >= targetRunes {
			break
		}
		sheet := findZipFile(zr, name)
		if sheet == nil {
			continue
		}
		xmlData, rerr := readZipEntryBounded(ctx, sheet, maxZipEntryBytes, budget)
		if rerr != nil {
			return "", rerr
		}
		remaining := targetRunes - totalRunes
		if targetRunes > 0 && remaining <= 0 {
			break
		}
		rows, rerr := parseWorksheetRows(ctx, xmlData, shared, remaining, budget)
		if rerr != nil {
			return "", rerr
		}
		for _, row := range rows {
			lines = append(lines, row)
			totalRunes += utf8.RuneCountInString(row) + 1
			if targetRunes > 0 && totalRunes >= targetRunes {
				break
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", ErrAttachmentUnreadable
	}
	return strings.Join(lines, "\n"), nil
}
