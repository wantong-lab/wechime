package wechat

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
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
	"unicode/utf16"
	"unicode/utf8"

	pdf "github.com/dslipak/pdf"

	"wx-todo-studio/core/internal/redact"
)

// MaxAttachmentBytes bounds one WeChat attachment file read for text
// extraction. Larger files are skipped without being loaded into memory.
const MaxAttachmentBytes = 8 * 1024 * 1024

const (
	defaultAttachmentMaxRunes = 1500
	maxZipEntryBytes          = 4 * 1024 * 1024 // per-entry uncompressed cap (zip-bomb guard)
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
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", wrapAttachmentContextError(ctxErr)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", wrapAttachmentContextError(err)
		}
		return "", err
	}
	if err := opCtx.Err(); err != nil {
		return "", wrapAttachmentContextError(err)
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

func readZipEntryBounded(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, ErrAttachmentUnreadable
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, ErrAttachmentUnreadable
	}
	if int64(len(data)) > limit {
		return nil, ErrAttachmentUnreadable
	}
	return data, nil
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
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", ErrAttachmentUnreadable
	}
	doc := findZipFile(zr, "word/document.xml")
	if doc == nil {
		return "", ErrAttachmentUnreadable
	}
	xmlData, err := readZipEntryBounded(doc, maxZipEntryBytes)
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
	steps := 0
	for {
		if steps&0x7F == 0 {
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		steps++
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
				b.WriteByte('\t')
			case "br", "cr":
				b.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				b.Write(t)
				collected += utf8.RuneCount(t)
				if targetRunes > 0 && collected >= targetRunes {
					return b.String(), nil
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				b.WriteByte('\n')
			case "tr":
				b.WriteByte('\n')
			case "tc":
				b.WriteByte('\t')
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

func parseSharedStrings(ctx context.Context, xmlData []byte) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []string
	dec := xml.NewDecoder(bytes.NewReader(xmlData))
	var current strings.Builder
	inSI := false
	inText := false
	steps := 0
	for {
		if steps&0xFF == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		steps++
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
				current.Write(t)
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

func parseWorksheetRows(ctx context.Context, xmlData []byte, shared []string, maxRunes int) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var rows []string
	dec := xml.NewDecoder(bytes.NewReader(xmlData))
	var rowCells []string
	var cell strings.Builder
	cellType := ""
	inValue := false
	inInlineText := false
	totalRunes := 0
	steps := 0
	for {
		if steps&0xFF == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		steps++
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				rowCells = rowCells[:0]
			case "c":
				cell.Reset()
				cellType = ""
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
				cell.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inValue = false
			case "t":
				inInlineText = false
			case "c":
				value := cell.String()
				switch cellType {
				case "s":
					if idx, perr := strconv.Atoi(strings.TrimSpace(value)); perr == nil && idx >= 0 && idx < len(shared) {
						value = shared[idx]
					} else {
						value = ""
					}
				case "inlineStr":
					// value already collected from <is><t>
				}
				rowCells = append(rowCells, value)
				cell.Reset()
				inValue = false
				inInlineText = false
			case "row":
				line := strings.TrimRight(strings.Join(rowCells, "\t"), " \t")
				if strings.TrimSpace(line) != "" {
					rows = append(rows, line)
					totalRunes += utf8.RuneCountInString(line) + 1
					if maxRunes > 0 && totalRunes >= maxRunes {
						return rows, nil
					}
				}
				rowCells = rowCells[:0]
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
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", ErrAttachmentUnreadable
	}
	var shared []string
	if ss := findZipFile(zr, "xl/sharedStrings.xml"); ss != nil {
		xmlData, rerr := readZipEntryBounded(ss, maxZipEntryBytes)
		if rerr != nil {
			return "", rerr
		}
		shared, err = parseSharedStrings(ctx, xmlData)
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
		xmlData, rerr := readZipEntryBounded(sheet, maxZipEntryBytes)
		if rerr != nil {
			return "", rerr
		}
		remaining := targetRunes - totalRunes
		if targetRunes > 0 && remaining <= 0 {
			break
		}
		rows, rerr := parseWorksheetRows(ctx, xmlData, shared, remaining)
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

// ---- pure-Go PDF text extraction ----

func extractPDFText(ctx context.Context, data []byte, targetRunes int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", ErrAttachmentUnreadable
	}
	if encryptedPDFRe.Match(data) {
		return "", ErrAttachmentUnreadable
	}
	if targetRunes <= 0 {
		targetRunes = minAttachmentTargetRunes
	}
	primary, primaryErr := extractPDFWithLib(ctx, data, targetRunes)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	primary = normalizeExtractedText(primary)
	pstats := statsForPDFText(primary)
	// Skip the expensive raw stream scan when the primary library extractor
	// already produced clean text.
	if primaryErr == nil && pstats.replacement == 0 && (pstats.cjk > 0 || pstats.letters >= 20) {
		if strings.TrimSpace(primary) == "" {
			return "", ErrAttachmentUnreadable
		}
		return primary, nil
	}
	fallback, fallbackErr := extractPDFRaw(ctx, data, targetRunes)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	fallback = normalizeExtractedText(fallback)
	chosen := choosePDFText(primary, primaryErr, fallback, fallbackErr)
	if strings.TrimSpace(chosen) == "" {
		return "", ErrAttachmentUnreadable
	}
	return chosen, nil
}

func extractPDFWithLib(ctx context.Context, data []byte, targetRunes int) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			text = ""
			err = ErrAttachmentUnreadable
		}
	}()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	reader, rerr := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if rerr != nil {
		return "", ErrAttachmentUnreadable
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	pages := reader.NumPage()
	if pages <= 0 {
		return "", nil
	}
	if pages > maxPDFPages {
		pages = maxPDFPages
	}
	if targetRunes <= 0 {
		targetRunes = minAttachmentTargetRunes
	}
	var b strings.Builder
	fonts := make(map[string]*pdf.Font)
	collected := 0
	for i := 1; i <= pages; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if collected >= targetRunes {
			break
		}
		page := reader.Page(i)
		if page.V.IsNull() {
			continue
		}
		for _, name := range page.Fonts() {
			if _, ok := fonts[name]; !ok {
				f := page.Font(name)
				fonts[name] = &f
			}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		pageText, perr := page.GetPlainText(fonts)
		if perr != nil {
			continue
		}
		b.WriteString(pageText)
		b.WriteByte('\n')
		collected += utf8.RuneCountInString(pageText) + 1
		if collected >= targetRunes {
			break
		}
		if b.Len() > maxPDFTextBytes {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return b.String(), nil
}

type pdfTextStats struct {
	runes       int
	cjk         int
	letters     int
	replacement int
}

func statsForPDFText(s string) pdfTextStats {
	var st pdfTextStats
	for _, r := range s {
		if r == utf8.RuneError {
			st.replacement++
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		st.runes++
		if unicode.Is(unicode.Han, r) {
			st.cjk++
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			st.letters++
		}
	}
	return st
}

func choosePDFText(primary string, primaryErr error, fallback string, fallbackErr error) string {
	p := statsForPDFText(primary)
	f := statsForPDFText(fallback)
	primaryOK := primaryErr == nil && p.runes > 0 && p.replacement == 0
	fallbackOK := fallbackErr == nil && f.runes > 0 && f.replacement == 0
	if primaryOK {
		// Prefer the raw fallback when the library output lost CJK glyphs
		// (for example a simple UTF-16BE PDF without a ToUnicode CMap).
		if fallbackOK && p.cjk == 0 && f.cjk > 0 {
			return fallback
		}
		if fallbackOK && p.replacement > f.replacement && f.letters > p.letters {
			return fallback
		}
		return primary
	}
	if fallbackOK {
		return fallback
	}
	if primaryErr == nil && p.runes > 0 {
		return primary
	}
	return ""
}

func extractPDFRaw(ctx context.Context, data []byte, targetRunes int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if targetRunes <= 0 {
		targetRunes = minAttachmentTargetRunes
	}
	var out strings.Builder
	collected := 0
	streamCount := 0
	pos := 0
	for pos < len(data) && streamCount < maxPDFStreams {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if collected >= targetRunes {
			break
		}
		idx := bytes.Index(data[pos:], []byte("stream"))
		if idx < 0 {
			break
		}
		keywordPos := pos + idx
		after := keywordPos + len("stream")
		// "endstream" must not be matched as a stream keyword.
		if keywordPos >= 6 && data[keywordPos-3] == 'd' && data[keywordPos-2] == 'n' && data[keywordPos-1] == 'e' {
			pos = after
			continue
		}
		if after >= len(data) || (data[after] != '\n' && data[after] != '\r') {
			pos = after
			continue
		}
		payloadStart := after
		if data[payloadStart] == '\r' && payloadStart+1 < len(data) && data[payloadStart+1] == '\n' {
			payloadStart += 2
		} else {
			payloadStart++
		}
		endIdx := bytes.Index(data[payloadStart:], []byte("endstream"))
		if endIdx < 0 {
			break
		}
		payload := data[payloadStart : payloadStart+endIdx]
		streamCount++
		dictStart := keywordPos - 2048
		if dictStart < 0 {
			dictStart = 0
		}
		dict := data[dictStart:keywordPos]
		dictStr := string(dict)
		if strings.Contains(dictStr, "/Subtype /Image") || strings.Contains(dictStr, "/Subtype/Image") ||
			strings.Contains(dictStr, "/DCTDecode") || strings.Contains(dictStr, "/JPXDecode") {
			pos = payloadStart + endIdx + len("endstream")
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		decoded := maybeInflatePDFStream(payload, dict)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		streamText := extractPDFContentText(decoded)
		if streamText != "" {
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(streamText)
			collected += utf8.RuneCountInString(streamText) + 1
			if collected >= targetRunes {
				break
			}
			if out.Len() > maxPDFTextBytes {
				break
			}
		}
		pos = payloadStart + endIdx + len("endstream")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s := strings.TrimSpace(out.String())
	if s == "" {
		return "", ErrAttachmentUnreadable
	}
	return s, nil
}

func maybeInflatePDFStream(payload, dict []byte) []byte {
	d := string(dict)
	if strings.Contains(d, "/FlateDecode") || strings.Contains(d, "/Fl ") {
		zr, err := zlib.NewReader(bytes.NewReader(payload))
		if err != nil {
			return payload
		}
		defer zr.Close()
		out, err := io.ReadAll(io.LimitReader(zr, maxZipEntryBytes+1))
		if err != nil || len(out) > maxZipEntryBytes {
			return payload
		}
		return out
	}
	return payload
}

var pdfDocDifferences = map[byte]rune{
	0x80: 0x2022, 0x81: 0x2020, 0x82: 0x2021, 0x83: 0x2026,
	0x84: 0x2014, 0x85: 0x2013, 0x86: 0x0192, 0x87: 0x2044,
	0x88: 0x2039, 0x89: 0x203a, 0x8a: 0x2212, 0x8b: 0x2030,
	0x8c: 0x201e, 0x8d: 0x201c, 0x8e: 0x201d, 0x8f: 0x2018,
	0x90: 0x2019, 0x91: 0x201a, 0x92: 0x2122, 0x93: 0xfb01,
	0x94: 0xfb02, 0x95: 0x0141, 0x96: 0x0152, 0x97: 0x0160,
	0x98: 0x0178, 0x99: 0x017d, 0x9a: 0x0131, 0x9b: 0x0142,
	0x9c: 0x0153, 0x9d: 0x0161, 0x9e: 0x017e, 0xa0: 0x20ac,
}

func decodePDFDocEncoding(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, c := range raw {
		if c < 0x80 {
			b.WriteRune(rune(c))
			continue
		}
		if r, ok := pdfDocDifferences[c]; ok {
			b.WriteRune(r)
			continue
		}
		if c == 0x9f || c == 0xad {
			continue
		}
		b.WriteRune(rune(c))
	}
	return b.String()
}

func decodeUTF16(raw []byte, bigEndian bool) (string, bool) {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return "", false
	}
	u := make([]uint16, 0, len(raw)/2)
	for i := 0; i < len(raw); i += 2 {
		if bigEndian {
			u = append(u, uint16(raw[i])<<8|uint16(raw[i+1]))
		} else {
			u = append(u, uint16(raw[i+1])<<8|uint16(raw[i]))
		}
	}
	decoded := utf16.Decode(u)
	for _, r := range decoded {
		if r == utf8.RuneError {
			return "", false
		}
		if !unicode.IsPrint(r) && !unicode.IsSpace(r) {
			return "", false
		}
	}
	return string(decoded), true
}

func decodePDFString(raw []byte, isHex bool) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		if s, ok := decodeUTF16(raw[2:], true); ok {
			return s
		}
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		if s, ok := decodeUTF16(raw[2:], false); ok {
			return s
		}
	}
	if utf8.Valid(raw) && !bytes.ContainsRune(raw, 0) {
		hasNonASCII := false
		for _, c := range raw {
			if c >= 0x80 {
				hasNonASCII = true
				break
			}
		}
		if !hasNonASCII || utf8.RuneCount(raw) < len(raw) {
			return string(raw)
		}
	}
	if isHex && len(raw)%2 == 0 {
		if s, ok := decodeUTF16(raw, true); ok {
			return s
		}
	}
	return decodePDFDocEncoding(raw)
}

func isPDFDelimiter(c byte) bool {
	switch c {
	case 0, 9, 10, 12, 13, 32, '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

// extractPDFContentText tokenizes one uncompressed PDF content stream and
// collects strings shown by Tj/TJ/'/" operators. Literal strings, hex strings,
// UTF-16BE/LE BOMs and UTF-8 Chinese payloads are decoded cleanly.
func extractPDFContentText(s []byte) string {
	var out strings.Builder
	pending := make([]string, 0, 4)
	flush := func(newline bool) {
		if len(pending) == 0 {
			return
		}
		if newline && out.Len() > 0 {
			out.WriteByte('\n')
		}
		for _, part := range pending {
			out.WriteString(part)
		}
		pending = pending[:0]
	}
	writeNewline := func() {
		if out.Len() == 0 {
			return
		}
		if s := out.String(); len(s) > 0 && s[len(s)-1] != '\n' {
			out.WriteByte('\n')
		}
	}
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == 0 || c == 9 || c == 10 || c == 12 || c == 13 || c == 32:
			i++
		case c == '%':
			for i < len(s) && s[i] != '\n' && s[i] != '\r' {
				i++
			}
		case c == '(':
			raw, next := parsePDFLiteralString(s, i+1)
			pending = append(pending, decodePDFString(raw, false))
			i = next
		case c == '<':
			if i+1 < len(s) && s[i+1] == '<' {
				i += 2
				continue
			}
			raw, next := parsePDFHexString(s, i+1)
			pending = append(pending, decodePDFString(raw, true))
			i = next
		case c == '>' || c == '[' || c == ']' || c == '{' || c == '}':
			i++
		case c == '/':
			i++
			for i < len(s) && !isPDFDelimiter(s[i]) {
				i++
			}
			pending = pending[:0]
		default:
			start := i
			for i < len(s) && !isPDFDelimiter(s[i]) {
				i++
			}
			token := string(s[start:i])
			if token == "" {
				i++
				continue
			}
			if isPDFNumber(token) {
				continue
			}
			switch token {
			case "Tj", "TJ":
				flush(false)
			case "'", "\"":
				flush(true)
			case "T*", "ET":
				pending = pending[:0]
				writeNewline()
			default:
				pending = pending[:0]
			}
		}
	}
	return strings.TrimSpace(out.String())
}

func isPDFNumber(token string) bool {
	if token == "" {
		return false
	}
	if token == "-" || token == "+" || token == "." {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '+' {
			continue
		}
		return false
	}
	return true
}

func parsePDFLiteralString(s []byte, i int) ([]byte, int) {
	var out []byte
	depth := 1
	for i < len(s) {
		c := s[i]
		if c == '\\' {
			i++
			if i >= len(s) {
				break
			}
			esc := s[i]
			switch esc {
			case 'n':
				out = append(out, '\n')
				i++
			case 'r':
				out = append(out, '\r')
				i++
			case 't':
				out = append(out, '\t')
				i++
			case 'b':
				out = append(out, '\b')
				i++
			case 'f':
				out = append(out, '\f')
				i++
			case '(', ')', '\\':
				out = append(out, esc)
				i++
			case '\r':
				i++
				if i < len(s) && s[i] == '\n' {
					i++
				}
			case '\n':
				i++
			default:
				if esc >= '0' && esc <= '7' {
					val := 0
					count := 0
					for i < len(s) && count < 3 && s[i] >= '0' && s[i] <= '7' {
						val = val*8 + int(s[i]-'0')
						i++
						count++
					}
					out = append(out, byte(val))
				} else {
					out = append(out, esc)
					i++
				}
			}
			continue
		}
		if c == '(' {
			depth++
			out = append(out, c)
			i++
			continue
		}
		if c == ')' {
			depth--
			i++
			if depth == 0 {
				return out, i
			}
			out = append(out, c)
			continue
		}
		out = append(out, c)
		i++
	}
	return out, i
}

func parsePDFHexString(s []byte, i int) ([]byte, int) {
	hexBuf := make([]byte, 0, 64)
	for i < len(s) && s[i] != '>' {
		c := s[i]
		i++
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == 0 {
			continue
		}
		hexBuf = append(hexBuf, c)
	}
	if i < len(s) && s[i] == '>' {
		i++
	}
	if len(hexBuf)%2 == 1 {
		hexBuf = append(hexBuf, '0')
	}
	out := make([]byte, 0, len(hexBuf)/2)
	for j := 0; j+1 < len(hexBuf); j += 2 {
		hi, ok1 := hexNibble(hexBuf[j])
		lo, ok2 := hexNibble(hexBuf[j+1])
		if !ok1 || !ok2 {
			continue
		}
		out = append(out, hi<<4|lo)
	}
	return out, i
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}
