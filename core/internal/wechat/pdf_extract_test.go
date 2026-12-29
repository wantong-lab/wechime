package wechat

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func compressBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pdfStreamObject(t *testing.T, num int, dict string, payload []byte, flate bool) string {
	t.Helper()
	var b bytes.Buffer
	data := payload
	extra := dict
	if flate {
		data = compressBytes(t, payload)
		extra = strings.TrimSpace(extra) + " /Filter /FlateDecode"
	}
	fmt.Fprintf(&b, "%d 0 obj\n<< %s /Length %d >>\nstream\n", num, extra, len(data))
	b.Write(data)
	b.WriteString("\nendstream\nendobj\n")
	return b.String()
}

func pdfObject(num int, body string) string {
	return fmt.Sprintf("%d 0 obj\n%s\nendobj\n", num, body)
}

func joinPDF(parts ...string) []byte {
	var b strings.Builder
	b.WriteString("%PDF-1.5\n")
	for _, p := range parts {
		b.WriteString(p)
		if !strings.HasSuffix(p, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteString("%%EOF\n")
	return []byte(b.String())
}

func writeTempPDF(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	writeFile(t, path, data)
	return path
}

func assertExtractBounded(t *testing.T, name string, data []byte, maxDur time.Duration) (string, error) {
	t.Helper()
	path := writeTempPDF(t, name, data)
	start := time.Now()
	got, err := ExtractAttachmentTextContext(context.Background(), path, 10000)
	elapsed := time.Since(start)
	if elapsed > maxDur {
		t.Fatalf("%s took %v, want < %v", name, elapsed, maxDur)
	}
	return got, err
}

func TestExtractPDFPoisonPillsReturnPromptlyWithoutLeaks(t *testing.T) {
	base := []string{
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>"),
	}
	font := pdfObject(5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	trailer := "trailer\n<< /Root 1 0 R >>\n"

	cases := []struct {
		name string
		data []byte
	}{
		{
			name: "corrupt_flate_stream",
			data: joinPDF(append(append([]string{}, base...),
				pdfStreamObject(t, 4, "/Filter /FlateDecode", []byte("(LEAK) Tj"), false),
				font, trailer)...),
		},
		{
			name: "malformed_hex_and_literal_strings",
			data: joinPDF(append(append([]string{}, base...),
				pdfStreamObject(t, 4, "", []byte("BT <ZZZZ (\\"+strings.Repeat("(", 64)), false),
				font, trailer)...),
		},
		{
			name: "cyclic_pages_kids",
			data: joinPDF(
				pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
				pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 2 >>"),
				pdfObject(3, "<< /Type /Pages /Kids [2 0 R 3 0 R] /Count 2 >>"),
				trailer,
			),
		},
		{
			name: "deeply_nested_open_parentheses",
			data: joinPDF(append(append([]string{}, base...),
				pdfStreamObject(t, 4, "", []byte("BT "+strings.Repeat("(", 50000)+" ET"), false),
				font, trailer)...),
		},
		{
			name: "malformed_objstm_offsets",
			data: joinPDF(
				pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
				pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
				pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>"),
				pdfStreamObject(t, 4, "", []byte("BT (OK) Tj ET"), false),
				// Non-monotonic and out-of-bounds offsets must be skipped entirely.
				pdfStreamObject(t, 7, "/Type /ObjStm /N 2 /First 8", []byte("1 0 2 999999\n<< /Type /Page >>"), false),
				pdfStreamObject(t, 8, "/Type /ObjStm /N 999999999 /First 4", []byte("1 0 "), false),
				trailer,
			),
		},
	}

	before := runtime.NumGoroutine()
	for _, tc := range cases {
		got, err := assertExtractBounded(t, tc.name+".pdf", tc.data, 200*time.Millisecond)
		if strings.Contains(got, "LEAK") {
			t.Fatalf("%s leaked raw stream bytes: %q", tc.name, got)
		}
		if tc.name == "malformed_objstm_offsets" {
			if err != nil || !strings.Contains(got, "OK") {
				t.Fatalf("%s should still extract valid page text: got=%q err=%v", tc.name, got, err)
			}
			continue
		}
		if err == nil || !errors.Is(err, ErrAttachmentUnreadable) || got != "" {
			t.Fatalf("%s = %q %v, want ErrAttachmentUnreadable", tc.name, got, err)
		}
	}
	runtime.GC()
	deadline := time.Now().Add(300 * time.Millisecond)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutine leak: before=%d after=%d", before, after)
	}
}

func TestExtractPDFFilterAndLengthSafety(t *testing.T) {
	base := []string{
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>"),
	}
	trailer := "trailer\n<< /Root 1 0 R >>\n"

	// Unsupported / multi filters and predictor > 1 must be skipped, never
	// decoded as raw plaintext even when the payload looks like content.
	badStreams := []string{
		pdfStreamObject(t, 4, "/Filter /DCTDecode", []byte("BT (LEAKDCT) Tj ET"), false),
		pdfStreamObject(t, 4, "/Filter [/FlateDecode /DCTDecode]", []byte("BT (LEAKMULTI) Tj ET"), false),
		pdfStreamObject(t, 4, "/Filter /FlateDecode /DecodeParms << /Predictor 2 >>", []byte("BT (LEAKPRED) Tj ET"), false),
		pdfStreamObject(t, 4, "/Filter /LZWDecode", []byte("BT (LEAKLZW) Tj ET"), false),
	}
	for i, st := range badStreams {
		got, err := assertExtractBounded(t, fmt.Sprintf("badfilter%d.pdf", i), joinPDF(append(append([]string{}, base...), st, trailer)...), 200*time.Millisecond)
		if err == nil || !errors.Is(err, ErrAttachmentUnreadable) {
			t.Fatalf("bad filter %d err = %v/%v, want ErrAttachmentUnreadable", i, got, err)
		}
		if strings.Contains(got, "LEAK") {
			t.Fatalf("bad filter %d leaked %q", i, got)
		}
	}

	// A stream without /Length must be skipped even if a neighboring object
	// (within 2048 bytes) declares /Length; dictionary bleed is forbidden.
	bleed := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>"),
		pdfStreamObject(t, 5, "", []byte("(NEIGHBOR) Tj"), false),
		"4 0 obj\n<< >>\nstream\n(LEAKBLEED) Tj\nendstream\nendobj\n",
		trailer,
	)
	got, err := assertExtractBounded(t, "bleed.pdf", bleed, 200*time.Millisecond)
	if err == nil || !errors.Is(err, ErrAttachmentUnreadable) || strings.Contains(got, "LEAK") {
		t.Fatalf("dictionary-bleed stream not skipped: got=%q err=%v", got, err)
	}

	// Indirect /Length is verified against the stream payload boundary.
	indirect := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>"),
		"4 0 obj\n<< /Length 6 0 R >>\nstream\nBT (INDLEN) Tj ET\nendstream\nendobj\n",
		pdfObject(6, fmt.Sprintf("%d", len("BT (INDLEN) Tj ET"))),
		trailer,
	)
	got, err = assertExtractBounded(t, "indirect-length.pdf", indirect, 200*time.Millisecond)
	if err != nil || !strings.Contains(got, "INDLEN") {
		t.Fatalf("indirect /Length extraction = %q %v", got, err)
	}

	// /Predictor 1 is allowed with FlateDecode.
	pred1 := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>"),
		pdfStreamObject(t, 4, "/Filter /FlateDecode /DecodeParms << /Predictor 1 >>", []byte("BT (PREDONE) Tj ET"), true),
		trailer,
	)
	got, err = assertExtractBounded(t, "predictor1.pdf", pred1, 200*time.Millisecond)
	if err != nil || !strings.Contains(got, "PREDONE") {
		t.Fatalf("predictor 1 extraction = %q %v", got, err)
	}
}

func buildRawPagePDF(t *testing.T, pageBodies [][]byte, flate bool) []byte {
	t.Helper()
	n := len(pageBodies)
	parts := make([]string, 0, 4+3*n)
	parts = append(parts, pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"))
	kids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		kids = append(kids, fmt.Sprintf("%d 0 R", 3+i))
	}
	parts = append(parts, pdfObject(2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)))
	fontObj := 3 + 2*n
	for i := 0; i < n; i++ {
		contentObj := 3 + n + i
		parts = append(parts, pdfObject(3+i, fmt.Sprintf(
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>",
			contentObj, fontObj)))
	}
	for i, body := range pageBodies {
		parts = append(parts, pdfStreamObject(t, 3+n+i, "", body, flate))
	}
	parts = append(parts, pdfObject(fontObj, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"))
	parts = append(parts, "trailer\n<< /Root 1 0 R >>\n")
	return joinPDF(parts...)
}

func TestExtractPDFPageTreeIsolationNeverLeaksPage9Plus(t *testing.T) {
	pages := make([][]byte, 12)
	for i := 0; i < 8; i++ {
		if i%2 == 0 {
			pages[i] = []byte("BT /F1 12 Tf ET")
		} else {
			pages[i] = []byte("q 100 0 0 100 0 0 cm /Im1 Do Q")
		}
	}
	for i := 8; i < 12; i++ {
		pages[i] = []byte(fmt.Sprintf("BT /F1 12 Tf (LEAKPAGE%02d) Tj ET", i+1))
	}
	data := buildRawPagePDF(t, pages, false)
	got, err := assertExtractBounded(t, "isolation.pdf", data, 200*time.Millisecond)
	if !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("page isolation err = %v got=%q, want ErrAttachmentUnreadable", err, got)
	}
	if strings.Contains(got, "LEAKPAGE") {
		t.Fatalf("page 9+ text leaked: %q", got)
	}
}

func TestExtractPDFIncrementalUpdateUsesLatestObjectRevision(t *testing.T) {
	data := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>"),
		pdfStreamObject(t, 4, "", []byte("BT (OLDREVISION) Tj ET"), false),
		"trailer\n<< /Root 1 0 R >>\n",
		pdfStreamObject(t, 4, "", []byte("BT (NEWREVISION) Tj ET"), false),
		"trailer\n<< /Root 1 0 R >>\n",
	)
	got, err := assertExtractBounded(t, "incremental.pdf", data, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("incremental extraction: %v", err)
	}
	if strings.Contains(got, "OLDREVISION") || !strings.Contains(got, "NEWREVISION") {
		t.Fatalf("latest revision not used: %q", got)
	}
}

func TestExtractPDFMultiFontCMapsAndMultiStreamInheritedResources(t *testing.T) {
	// F1: mixed 1-byte / 2-byte codespace, bfchar mappings.
	cmap1 := `/CIDInit /ProcSet findresource begin
12 dict begin
begincmap
1 begincodespacerange
<00> <7F>
<8000> <FFFF>
endcodespacerange
3 beginbfchar
<41> <7532>
<42> <4E59>
<8001> <4E19>
endbfchar
endcmap
end end`
	// F2: 2-byte codespace, bfrange scalar + array, bfchar surrogate pair emoji.
	cmap2 := `/CIDInit /ProcSet findresource begin
begincmap
1 begincodespacerange
<0000> <FFFF>
endcodespacerange
1 beginbfrange
<0061> <0063> <0061>
endbfrange
1 beginbfrange
<0064> <0066> [<4E00> <4E01> <4E02>]
endbfrange
2 beginbfchar
<0001> <D83DDE00>
<0002> <4E2D>
endbfchar
endcmap`
	// F3 intentionally maps the same 0x41 code to a different glyph so global
	// CMap bleed across fonts is detectable.
	cmap3 := `begincmap
1 begincodespacerange
<00> <FF>
endcodespacerange
1 beginbfchar
<41> <005A>
endbfchar
endcmap`

	content1 := "BT /F1 12 Tf <4142> Tj <41800142> Tj /F2 12 Tf <00010002006100620063006400650066> Tj /F3 12 Tf (A) Tj"
	// Stream 2 relies on the active font (F3) carried over from stream 1, then
	// switches back to F1/F2.
	content2 := "BT <41> Tj /F1 12 Tf <42> Tj /F2 12 Tf <006B> Tj ET"

	parts := []string{
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 10 0 R /F2 11 0 R /F3 12 0 R >> >> >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents [4 0 R 5 0 R] >>"),
		pdfStreamObject(t, 4, "", []byte(content1), false),
		pdfStreamObject(t, 5, "", []byte(content2), true),
		pdfObject(10, "<< /Type /Font /Subtype /Type0 /BaseFont /Test1 /ToUnicode 20 0 R >>"),
		pdfObject(11, "<< /Type /Font /Subtype /Type0 /BaseFont /Test2 /ToUnicode 21 0 R >>"),
		pdfObject(12, "<< /Type /Font /Subtype /Type0 /BaseFont /Test3 /ToUnicode 22 0 R >>"),
		pdfStreamObject(t, 20, "", []byte(cmap1), false),
		pdfStreamObject(t, 21, "", []byte(cmap2), true),
		pdfStreamObject(t, 22, "", []byte(cmap3), false),
		"trailer\n<< /Root 1 0 R >>\n",
	}
	got, err := assertExtractBounded(t, "cmaps.pdf", joinPDF(parts...), 500*time.Millisecond)
	if err != nil {
		t.Fatalf("multi-font PDF extraction: %v", err)
	}
	for _, want := range []string{"甲乙", "甲丙乙", "😀中abc一丁丂", "Z", "Z乙"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	// F2 has no mapping for 0x006B, but it must decode as plain 'k' (unmapped
	// 2-byte default) rather than inheriting F1/F3 CMaps.
	if !strings.Contains(got, "k") {
		t.Fatalf("missing default 2-byte decode in %q", got)
	}
}

func TestExtractPDFObjectStreamDictionaries(t *testing.T) {
	entries := []struct {
		num  int
		body string
	}{
		{1, "<< /Type /Catalog /Pages 2 0 R >>"},
		{2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
		{3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>"},
		{5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"},
	}
	var header, bodies strings.Builder
	for _, ent := range entries {
		fmt.Fprintf(&header, "%d %d ", ent.num, bodies.Len())
		bodies.WriteString(ent.body)
		bodies.WriteByte('\n')
	}
	payload := []byte(header.String() + bodies.String())
	objStm := pdfStreamObject(t, 7, fmt.Sprintf("/Type /ObjStm /N %d /First %d", len(entries), header.Len()), payload, true)
	data := joinPDF(
		objStm,
		pdfStreamObject(t, 4, "", []byte("BT /F1 12 Tf (ObjStmText) Tj ET"), false),
		"trailer\n<< /Root 1 0 R >>\n",
	)
	got, err := assertExtractBounded(t, "objstm.pdf", data, 300*time.Millisecond)
	if err != nil || !strings.Contains(got, "ObjStmText") {
		t.Fatalf("ObjStm extraction = %q %v", got, err)
	}
}

func TestExtractPDFOversizedBFRangeIsCapped(t *testing.T) {
	cmap := `begincmap
1 begincodespacerange
<0000> <FFFF>
endcodespacerange
1 beginbfrange
<0000> <FFFF> <0000>
endbfrange
1 beginbfchar
<0041> <4E2D>
endbfchar
endcmap`
	data := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>"),
		pdfStreamObject(t, 4, "", []byte("BT /F1 12 Tf <0041> Tj ET"), false),
		pdfObject(5, "<< /Type /Font /Subtype /Type0 /BaseFont /Test /ToUnicode 6 0 R >>"),
		pdfStreamObject(t, 6, "", []byte(cmap), true),
		"trailer\n<< /Root 1 0 R >>\n",
	)
	path := writeTempPDF(t, "bigrange.pdf", data)
	start := time.Now()
	got, err := ExtractAttachmentTextContext(context.Background(), path, 1000)
	elapsed := time.Since(start)
	if err != nil || !strings.Contains(got, "中") {
		t.Fatalf("bfrange cap extraction = %q %v", got, err)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("oversized bfrange took %v, want < 200ms", elapsed)
	}
}

func TestExtractPDFFindRootIgnoresNonCatalogRawRootAndKeepsPageIsolation(t *testing.T) {
	// Real trailer /Root points to a valid 1-page Catalog. A later object 99
	// (non-Catalog) embeds the raw text "/Root 99 0 R", and a later page-9-like
	// stream holds obsolete text. Root resolution must keep the catalog root
	// and strict page-tree isolation must never fall back to linear scanning.
	data := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>"),
		pdfStreamObject(t, 4, "", []byte("BT /F1 12 Tf (PAGEONE) Tj ET"), false),
		pdfObject(5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"),
		"trailer\n<< /Root 1 0 R >>\n",
		pdfObject(99, "<< /Type /NotCatalog /Marker (/Root 99 0 R) >>"),
		pdfStreamObject(t, 100, "", []byte("BT /F1 12 Tf (OBSOLETEPAGE9) Tj ET"), false),
	)
	got, err := assertExtractBounded(t, "root-later-decoy.pdf", data, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("catalog-root extraction: %v", err)
	}
	if !strings.Contains(got, "PAGEONE") {
		t.Fatalf("valid page 1 missing: %q", got)
	}
	if strings.Contains(got, "OBSOLETEPAGE9") || strings.Contains(got, "OBSOLETE") {
		t.Fatalf("later non-catalog /Root caused obsolete stream leak: %q", got)
	}

	// Raw /Root fallback still works when Steps 1-2 find no trailer/root dict.
	noTrailer := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>"),
		pdfStreamObject(t, 4, "", []byte("BT /F1 12 Tf (RAWFALLBACK) Tj ET"), false),
		pdfObject(5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"),
		"% /Root 1 0 R\n",
	)
	got, err = assertExtractBounded(t, "raw-root-fallback.pdf", noTrailer, 200*time.Millisecond)
	if err != nil || !strings.Contains(got, "RAWFALLBACK") {
		t.Fatalf("raw /Root fallback extraction = %q %v", got, err)
	}
}

func TestParseWorksheetRowsSharedIndexNotTruncatedByRuneBudget(t *testing.T) {
	shared := make([]string, 11)
	shared[0] = "AAAA"
	shared[1] = "WRONGSTRING"
	shared[10] = "TARGETSTRING"
	sheetXML := `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>10</v></c></row>` +
		`</sheetData></worksheet>`
	rows, err := parseWorksheetRows(context.Background(), []byte(sheetXML), shared, 6)
	if err != nil {
		t.Fatalf("parseWorksheetRows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %#v, want 1", rows)
	}
	// Remaining budget after "AAAA\t" is 1 rune; the index "10" must resolve to
	// shared[10] ("TARGETSTRING") and then truncate to "T", never shared[1].
	if rows[0] != "AAAA\tT" {
		t.Fatalf("row = %q, want %q (wrong shared-string index resolved)", rows[0], "AAAA\tT")
	}
	if strings.Contains(rows[0], "WRONG") {
		t.Fatalf("shared index 10 was truncated to wrong index: %q", rows[0])
	}
	if runes := utf8.RuneCountInString(rows[0]); runes > 6 {
		t.Fatalf("row runes = %d, want <= 6", runes)
	}
}

func TestExtractPDFParentDeadlineInterruptsParse(t *testing.T) {
	large := []byte("BT " + strings.Repeat("(", 7_000_000))
	data := buildRawPagePDF(t, [][]byte{large}, false)
	path := writeTempPDF(t, "slow-parse.pdf", data)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
	defer cancel()
	start := time.Now()
	got, err := ExtractAttachmentTextContext(ctx, path, 10000)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrAttachmentUnreadable) {
		t.Fatalf("parent deadline err = %v got=%q, want wrapped DeadlineExceeded", err, got)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("parent deadline took %v, want prompt return", elapsed)
	}
	if got != "" {
		t.Fatalf("deadline returned text: %q", got)
	}
}

func TestExtractPDFShortFlateName(t *testing.T) {
	data := joinPDF(
		pdfObject(1, "<< /Type /Catalog /Pages 2 0 R >>"),
		pdfObject(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		pdfObject(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>"),
		pdfStreamObject(t, 4, "", []byte("BT (SHORTFLATE) Tj ET"), true),
		"trailer\n<< /Root 1 0 R >>\n",
	)
	// Rewrite the appended /Filter /FlateDecode to the PDF abbreviation /Fl.
	data = bytes.ReplaceAll(data, []byte("/FlateDecode"), []byte("/Fl"))
	got, err := assertExtractBounded(t, "short-flate.pdf", data, 200*time.Millisecond)
	if err != nil || !strings.Contains(got, "SHORTFLATE") {
		t.Fatalf("short /Fl extraction = %q %v", got, err)
	}
}

func TestExtractXLSXSharedStringAmplificationGuard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "amp.xlsx")
	huge := strings.Repeat("汉", 35000) // ~105 KB shared string
	shared := `<?xml version="1.0" encoding="UTF-8"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>` + huge + `</t></si></sst>`
	var sheet strings.Builder
	sheet.WriteString(`<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1">`)
	for i := 0; i < 500; i++ {
		sheet.WriteString(`<c t="s"><v>0</v></c>`)
	}
	sheet.WriteString(`</row></sheetData></worksheet>`)
	writeZip(t, path, []zipEntry{
		{name: "xl/sharedStrings.xml", data: []byte(shared)},
		{name: "xl/worksheets/sheet1.xml", data: []byte(sheet.String())},
	})
	start := time.Now()
	got, err := ExtractAttachmentTextContext(context.Background(), path, 10000)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("amplification xlsx extraction: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("amplification xlsx took %v", elapsed)
	}
	if runes := utf8.RuneCountInString(got); runes > 9000 {
		t.Fatalf("amplified output runes = %d, want bounded near 8000", runes)
	}
	if len(got) > 64*1024 {
		t.Fatalf("amplified output bytes = %d, want bounded", len(got))
	}
	// Ensure the file really was parsed and not silently rejected by mistake.
	if !strings.Contains(got, "汉") {
		t.Fatalf("xlsx extraction lost shared string content")
	}
	_ = os.Remove(path)
}
