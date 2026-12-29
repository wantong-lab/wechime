package wechat

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type zipEntry struct {
	name string
	data []byte
}

func writeZip(t *testing.T, path string, entries []zipEntry) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, ent := range entries {
		w, err := zw.Create(ent.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(ent.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func makeDocx(t *testing.T, path, xmlBody string) {
	t.Helper()
	doc := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
		xmlBody + `</w:body></w:document>`
	writeZip(t, path, []zipEntry{
		{name: "[Content_Types].xml", data: []byte(`<?xml version="1.0"?><Types/>`)},
		{name: "word/document.xml", data: []byte(doc)},
	})
}

func makeXLSX(t *testing.T, path string) {
	t.Helper()
	shared := `<?xml version="1.0" encoding="UTF-8"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<si><t>姓名</t></si><si><t>分数</t></si><si><r><t>张</t></r><r><t>三</t></r></si></sst>`
	sheet1 := `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>` +
		`<row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"><v>95</v></c><c r="C2" t="inlineStr"><is><t>备注</t></is></c></row>` +
		`</sheetData></worksheet>`
	sheet2 := `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		`<row r="1"><c r="A1" t="inlineStr"><is><t>第二页</t></is></c></row></sheetData></worksheet>`
	writeZip(t, path, []zipEntry{
		{name: "xl/sharedStrings.xml", data: []byte(shared)},
		{name: "xl/worksheets/sheet1.xml", data: []byte(sheet1)},
		{name: "xl/worksheets/sheet2.xml", data: []byte(sheet2)},
	})
}

func buildTestPDF(t *testing.T, content []byte, flate, encrypted bool) []byte {
	t.Helper()
	stream := content
	extraDict := ""
	if flate {
		var buf bytes.Buffer
		zw := zlib.NewWriter(&buf)
		if _, err := zw.Write(content); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		stream = buf.Bytes()
		extraDict = " /Filter /FlateDecode"
	}
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, 6)
	writeObj := func(n int, body string, objStream []byte) {
		offsets[n] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n", n)
		if objStream != nil {
			fmt.Fprintf(&out, "<< /Length %d%s >>\nstream\n", len(objStream), extraDict)
			out.Write(objStream)
			out.WriteString("\nendstream\n")
		} else {
			out.WriteString(body)
		}
		out.WriteString("\nendobj\n")
	}
	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>", nil)
	writeObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>", nil)
	writeObj(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>", nil)
	writeObj(4, "", stream)
	writeObj(5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>", nil)
	xref := out.Len()
	out.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offsets[i])
	}
	trailer := "<< /Size 6 /Root 1 0 R"
	if encrypted {
		trailer += " /Encrypt 6 0 R"
	}
	fmt.Fprintf(&out, "trailer\n%s >>\nstartxref\n%d\n%%%%EOF\n", trailer, xref)
	return out.Bytes()
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLocateAttachmentFileMonthsAndSafety(t *testing.T) {
	accountDir := t.TempDir()
	ts := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local).Unix()
	root := filepath.Join(accountDir, "msg", "file")
	writeFile(t, filepath.Join(root, "2026-12", "方案.docx"), []byte("docx"))
	writeFile(t, filepath.Join(root, "2026-11", "上月.pdf"), []byte("pdf"))
	writeFile(t, filepath.Join(root, "2027-01", "下月.xlsx"), []byte("xlsx"))

	got, err := LocateAttachmentFile(accountDir, "方案.docx", ts)
	if err != nil || got != filepath.Join(root, "2026-12", "方案.docx") {
		t.Fatalf("current month locate = %q %v", got, err)
	}
	got, err = LocateAttachmentFile(accountDir, "上月.pdf", ts)
	if err != nil || !strings.HasSuffix(got, filepath.Join("2026-11", "上月.pdf")) {
		t.Fatalf("prev month locate = %q %v", got, err)
	}
	got, err = LocateAttachmentFile(accountDir, "下月.xlsx", ts)
	if err != nil || !strings.HasSuffix(got, filepath.Join("2027-01", "下月.xlsx")) {
		t.Fatalf("next month locate = %q %v", got, err)
	}

	// Invalid / traversal file names are rejected before touching disk.
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "../evil.txt", "a..b", "a\x00b", "/etc/passwd"} {
		if _, err := LocateAttachmentFile(accountDir, bad, ts); err == nil {
			t.Fatalf("unsafe name %q was accepted", bad)
		}
	}
	if _, err := LocateAttachmentFile(accountDir, "missing.docx", ts); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("missing attachment err = %v", err)
	}

	// Symlink targets are rejected.
	linkPath := filepath.Join(root, "2026-12", "link.docx")
	if err := os.Symlink(filepath.Join(root, "2026-12", "方案.docx"), linkPath); err != nil {
		t.Fatal(err)
	}
	if p, err := LocateAttachmentFile(accountDir, "link.docx", ts); err == nil {
		t.Fatalf("symlink accepted: %s", p)
	}

	// Oversized attachments are rejected without reading the body.
	bigPath := filepath.Join(root, "2026-12", "big.pdf")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxAttachmentBytes + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := LocateAttachmentFile(accountDir, "big.pdf", ts); !errors.Is(err, ErrAttachmentTooLarge) {
		t.Fatalf("oversized locate err = %v", err)
	}
	if _, err := ExtractAttachmentText(bigPath, 100); !errors.Is(err, ErrAttachmentTooLarge) {
		t.Fatalf("oversized extract err = %v", err)
	}

	// Empty files are not usable.
	emptyPath := filepath.Join(root, "2026-12", "empty.docx")
	writeFile(t, emptyPath, nil)
	if _, err := LocateAttachmentFile(accountDir, "empty.docx", ts); err == nil {
		t.Fatal("zero-byte attachment accepted")
	}
	if _, err := ExtractAttachmentText(emptyPath, 100); err == nil {
		t.Fatal("zero-byte extraction accepted")
	}
}

func TestLocateAttachmentFileUnknownTimestampScansSixNewestMonths(t *testing.T) {
	accountDir := t.TempDir()
	root := filepath.Join(accountDir, "msg", "file")
	for m := 1; m <= 8; m++ {
		writeFile(t, filepath.Join(root, fmt.Sprintf("2026-%02d", m), "all.txt"), []byte("x"))
	}
	writeFile(t, filepath.Join(root, "2026-02", "old-only.docx"), []byte("x"))
	writeFile(t, filepath.Join(root, "2026-05", "recent.docx"), []byte("x"))

	if _, err := LocateAttachmentFile(accountDir, "old-only.docx", 0); err == nil {
		t.Fatal("month outside 6 newest should not be scanned")
	}
	got, err := LocateAttachmentFile(accountDir, "recent.docx", 0)
	if err != nil || !strings.HasSuffix(got, filepath.Join("2026-05", "recent.docx")) {
		t.Fatalf("recent month locate = %q %v", got, err)
	}
	// Non-directory month-looking entries are ignored.
	writeFile(t, filepath.Join(root, "2026-09"), []byte("not a dir"))
	if _, err := LocateAttachmentFile(accountDir, "recent.docx", 0); err != nil {
		t.Fatalf("locate with stray file: %v", err)
	}
}

func TestExtractDocxTextScrubbingAndBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "方案.docx")
	makeDocx(t, path, `<w:p><w:r><w:t>项目</w:t></w:r><w:r><w:t xml:space="preserve"> 报告</w:t></w:r></w:p>`+
		`<w:p><w:r><w:t>立即提交</w:t></w:r></w:p>`)
	got, err := ExtractAttachmentText(path, 0)
	if err != nil {
		t.Fatalf("ExtractAttachmentText docx: %v", err)
	}
	if !strings.Contains(got, "项目 报告") || !strings.Contains(got, "立即提交") {
		t.Fatalf("docx text = %q", got)
	}

	// Secret scrubbing and truncation to maxRunes.
	secretHex := strings.Repeat("ab", 32)
	secretPath := filepath.Join(dir, "secret.docx")
	makeDocx(t, secretPath, `<w:p><w:r><w:t>key sk-live-secret12345678 hex `+secretHex+`</w:t></w:r></w:p>`)
	scrubbed, err := ExtractAttachmentText(secretPath, 0)
	if err != nil {
		t.Fatalf("scrub docx: %v", err)
	}
	if strings.Contains(scrubbed, "sk-live-secret12345678") || strings.Contains(scrubbed, secretHex) {
		t.Fatalf("docx secret leaked: %q", scrubbed)
	}
	if !strings.Contains(scrubbed, "sk-[REDACTED]") || !strings.Contains(scrubbed, "[REDACTED]") {
		t.Fatalf("docx scrubbed text missing markers: %q", scrubbed)
	}

	longPath := filepath.Join(dir, "long.docx")
	makeDocx(t, longPath, `<w:p><w:r><w:t>`+strings.Repeat("字", 2000)+`</w:t></w:r></w:p>`)
	truncated, err := ExtractAttachmentText(longPath, 10)
	if err != nil {
		t.Fatalf("truncate docx: %v", err)
	}
	if utf8.RuneCountInString(truncated) > 10 || truncated == "" {
		t.Fatalf("truncated runes = %d (%q)", utf8.RuneCountInString(truncated), truncated)
	}
	defaultCapped, err := ExtractAttachmentText(longPath, 0)
	if err != nil {
		t.Fatalf("default cap docx: %v", err)
	}
	if utf8.RuneCountInString(defaultCapped) != 1500 {
		t.Fatalf("default max runes = %d, want 1500", utf8.RuneCountInString(defaultCapped))
	}

	// Zip-bomb style oversized uncompressed entry is rejected.
	bombPath := filepath.Join(dir, "bomb.docx")
	writeZip(t, bombPath, []zipEntry{{name: "word/document.xml", data: bytes.Repeat([]byte("a"), maxZipEntryBytes+16)}})
	if _, err := ExtractAttachmentText(bombPath, 100); !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("oversized docx entry err = %v", err)
	}
}

func TestExtractXLSXText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "成绩.xlsx")
	makeXLSX(t, path)
	got, err := ExtractAttachmentText(path, 0)
	if err != nil {
		t.Fatalf("ExtractAttachmentText xlsx: %v", err)
	}
	for _, want := range []string{"姓名\t分数", "张三\t95\t备注", "第二页"} {
		if !strings.Contains(got, want) {
			t.Errorf("xlsx text missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "sheet3") {
		t.Fatalf("unexpected sheet marker: %s", got)
	}
}

func TestExtractPDFTextPureGoUTF16AndErrors(t *testing.T) {
	dir := t.TempDir()
	// ASCII PDF via the bounded pure-Go extractor.
	asciiPath := filepath.Join(dir, "ascii.pdf")
	writeFile(t, asciiPath, buildTestPDF(t, []byte("BT /F1 12 Tf 72 720 Td (Hello PDF) Tj ET"), false, false))
	got, err := ExtractAttachmentText(asciiPath, 0)
	if err != nil || !strings.Contains(got, "Hello PDF") {
		t.Fatalf("ascii pdf = %q %v", got, err)
	}

	// UTF-16BE BOM Chinese payload in a simple PDF without ToUnicode CMap.
	hexPayload := "BT /F1 12 Tf 72 720 Td <FEFF4E2D65876D4B8BD5> Tj ET"
	utf16Path := filepath.Join(dir, "cn.pdf")
	writeFile(t, utf16Path, buildTestPDF(t, []byte(hexPayload), false, false))
	got, err = ExtractAttachmentText(utf16Path, 0)
	if err != nil || !strings.Contains(got, "中文测试") {
		t.Fatalf("utf16 pdf = %q %v", got, err)
	}

	// Flate-compressed content stream with UTF-16BE Chinese text.
	flatePath := filepath.Join(dir, "cn-flate.pdf")
	writeFile(t, flatePath, buildTestPDF(t, []byte(hexPayload), true, false))
	got, err = ExtractAttachmentText(flatePath, 0)
	if err != nil || !strings.Contains(got, "中文测试") {
		t.Fatalf("flate utf16 pdf = %q %v", got, err)
	}

	// Encrypted PDF is rejected gracefully.
	encPath := filepath.Join(dir, "encrypted.pdf")
	writeFile(t, encPath, buildTestPDF(t, []byte(hexPayload), false, true))
	if _, err := ExtractAttachmentText(encPath, 0); !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("encrypted pdf err = %v", err)
	}

	// Scanned (no text operators) PDF is rejected gracefully.
	scanPath := filepath.Join(dir, "scanned.pdf")
	writeFile(t, scanPath, buildTestPDF(t, []byte("BT /F1 12 Tf 72 720 Td ET"), false, false))
	if _, err := ExtractAttachmentText(scanPath, 0); !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("scanned pdf err = %v", err)
	}

	// Corrupt PDF payload is rejected gracefully.
	corruptPath := filepath.Join(dir, "corrupt.pdf")
	writeFile(t, corruptPath, []byte("%PDF-1.4\nnot really a pdf"))
	if _, err := ExtractAttachmentText(corruptPath, 0); !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("corrupt pdf err = %v", err)
	}

	// PDF secret scrubbing.
	secretHex := strings.Repeat("cd", 32)
	secretPDF := filepath.Join(dir, "secret.pdf")
	writeFile(t, secretPDF, buildTestPDF(t, []byte("BT /F1 12 Tf 72 720 Td (token sk-live-secret12345678 "+secretHex+") Tj ET"), false, false))
	scrubbed, err := ExtractAttachmentText(secretPDF, 0)
	if err != nil {
		t.Fatalf("scrub pdf: %v", err)
	}
	if strings.Contains(scrubbed, "sk-live-secret12345678") || strings.Contains(scrubbed, secretHex) {
		t.Fatalf("pdf secret leaked: %q", scrubbed)
	}
}

func TestExtractAttachmentUnsupportedAndSymlink(t *testing.T) {
	dir := t.TempDir()
	txt := filepath.Join(dir, "note.txt")
	writeFile(t, txt, []byte("hello"))
	if _, err := ExtractAttachmentText(txt, 100); !errors.Is(err, ErrAttachmentUnsupported) {
		t.Fatalf("unsupported ext err = %v", err)
	}
	target := filepath.Join(dir, "real.docx")
	makeDocx(t, target, `<w:p><w:r><w:t>安全</w:t></w:r></w:p>`)
	link := filepath.Join(dir, "link.docx")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractAttachmentText(link, 100); !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("symlink extraction err = %v", err)
	}
	// Empty docx body -> unreadable.
	emptyDocx := filepath.Join(dir, "empty-body.docx")
	makeDocx(t, emptyDocx, `<w:p></w:p>`)
	if _, err := ExtractAttachmentText(emptyDocx, 100); !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("empty docx err = %v", err)
	}
}

func escapePDFLiteral(s string) string {
	r := strings.NewReplacer(`\\`, `\\\\`, `(`, `\\(`, `)`, `\\)`)
	return r.Replace(s)
}

// buildMultiPageTestPDF builds a valid uncompressed PDF with one content
// stream per page so tests can exercise page-limit and early-stop behavior.
func buildMultiPageTestPDF(t *testing.T, pageTexts []string) []byte {
	t.Helper()
	n := len(pageTexts)
	if n == 0 {
		t.Fatal("buildMultiPageTestPDF requires at least one page")
	}
	fontObj := 3 + 2*n
	totalObjs := fontObj // object numbers 1..fontObj
	offsets := make([]int, totalObjs+1)
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	writeObj := func(num int, body string, stream []byte) {
		offsets[num] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n", num)
		if stream != nil {
			fmt.Fprintf(&out, "<< /Length %d >>\nstream\n", len(stream))
			out.Write(stream)
			out.WriteString("\nendstream\n")
		} else {
			out.WriteString(body)
		}
		out.WriteString("\nendobj\n")
	}
	kids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		kids = append(kids, fmt.Sprintf("%d 0 R", 3+i))
	}
	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>", nil)
	writeObj(2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n), nil)
	for i, text := range pageTexts {
		pageObj := 3 + i
		contentObj := 3 + n + i
		writeObj(pageObj, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>", contentObj, fontObj), nil)
		stream := []byte(fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", escapePDFLiteral(text)))
		writeObj(contentObj, "", stream)
	}
	writeObj(fontObj, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>", nil)
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", totalObjs+1)
	for i := 1; i <= totalObjs; i++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", totalObjs+1, xref)
	return out.Bytes()
}

func TestExtractPDFMultiPageEarlyStop(t *testing.T) {
	dir := t.TempDir()
	pages := make([]string, 6)
	for i := range pages {
		pages[i] = fmt.Sprintf("PAGE%02d ", i+1) + strings.Repeat("A", 2000)
	}
	path := filepath.Join(dir, "manual.pdf")
	writeFile(t, path, buildMultiPageTestPDF(t, pages))
	// maxRunes=10000 -> targetRunes capped at 8000 (4 pages of ~2007 runes),
	// so pages 5/6 must never be decoded.
	got, err := ExtractAttachmentTextContext(context.Background(), path, 10000)
	if err != nil {
		t.Fatalf("ExtractAttachmentTextContext: %v", err)
	}
	if !strings.Contains(got, "PAGE01") || !strings.Contains(got, "PAGE04") {
		t.Fatalf("early pages missing: got %d runes", utf8.RuneCountInString(got))
	}
	if strings.Contains(got, "PAGE05") || strings.Contains(got, "PAGE06") {
		t.Fatalf("early stop failed: late pages were decoded (runes=%d)", utf8.RuneCountInString(got))
	}
	if runes := utf8.RuneCountInString(got); runes > 8200 {
		t.Fatalf("extracted runes = %d, want bounded near targetRunes 8000", runes)
	}

	// Page limit: 12 short pages with a huge target still stop at maxPDFPages=8.
	shortPages := make([]string, 12)
	for i := range shortPages {
		shortPages[i] = fmt.Sprintf("SMALLPAGE%02d", i+1)
	}
	capPath := filepath.Join(dir, "cap.pdf")
	writeFile(t, capPath, buildMultiPageTestPDF(t, shortPages))
	capped, err := ExtractAttachmentTextContext(context.Background(), capPath, 10000)
	if err != nil {
		t.Fatalf("ExtractAttachmentTextContext cap: %v", err)
	}
	if !strings.Contains(capped, "SMALLPAGE08") {
		t.Fatalf("page 8 missing under cap: %q", capped)
	}
	if strings.Contains(capped, "SMALLPAGE09") || strings.Contains(capped, "SMALLPAGE12") {
		t.Fatalf("maxPDFPages cap not enforced: %q", capped)
	}
	if maxPDFPages != 8 || maxPDFStreams != 40 {
		t.Fatalf("PDF limits = pages:%d streams:%d, want 8/40", maxPDFPages, maxPDFStreams)
	}
	if attachmentTargetRunes(500) != 1000 || attachmentTargetRunes(1500) != 3000 || attachmentTargetRunes(10000) != 8000 {
		t.Fatalf("targetRunes mapping wrong: 500=%d 1500=%d 10000=%d",
			attachmentTargetRunes(500), attachmentTargetRunes(1500), attachmentTargetRunes(10000))
	}
}

func TestExtractAttachmentTextContextCanceledReturnsPromptly(t *testing.T) {
	dir := t.TempDir()
	pages := make([]string, 8)
	for i := range pages {
		pages[i] = fmt.Sprintf("CANCEL%02d ", i+1) + strings.Repeat("B", 1000)
	}
	pdfPath := filepath.Join(dir, "cancel.pdf")
	writeFile(t, pdfPath, buildMultiPageTestPDF(t, pages))
	docxPath := filepath.Join(dir, "cancel.docx")
	var bigBody strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&bigBody, `<w:p><w:r><w:t>段落%d内容</w:t></w:r></w:p>`, i)
	}
	makeDocx(t, docxPath, bigBody.String())

	// Pre-canceled context returns immediately for both PDF and DOCX.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, path := range []string{pdfPath, docxPath} {
		start := time.Now()
		got, err := ExtractAttachmentTextContext(ctx, path, 500)
		elapsed := time.Since(start)
		if err == nil || got != "" {
			t.Fatalf("canceled %s: got=%q err=%v, want empty error", filepath.Base(path), got, err)
		}
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrAttachmentUnreadable) {
			t.Fatalf("canceled %s err = %v, want context.Canceled + ErrAttachmentUnreadable", filepath.Base(path), err)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("canceled %s took %v, want prompt return", filepath.Base(path), elapsed)
		}
	}
	// Already-expired parent deadline is respected the same way.
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if _, err := ExtractAttachmentTextContext(expired, pdfPath, 500); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired deadline err = %v, want context.DeadlineExceeded", err)
	}
}
