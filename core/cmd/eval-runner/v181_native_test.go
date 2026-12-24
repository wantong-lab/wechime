package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestV181SyntheticImagePayloadsDistinctAndDecodable(t *testing.T) {
	b := &synthBackend{}
	formats := map[string]int{}
	var prev []byte
	for _, id := range []string{
		"11111111111111111111111111111111",
		"22222222222222222222222222222222",
		"33333333333333333333333333333333",
		"44444444444444444444444444444444",
		"55555555555555555555555555555555",
		"66666666666666666666666666666666",
		"77777777777777777777777777777777",
		"88888888888888888888888888888888",
	} {
		img, err := b.ReadDecryptedImage(context.Background(), "acct", id, "talker", 0)
		if err != nil {
			t.Fatalf("ReadDecryptedImage(%s): %v", id, err)
		}
		if len(img.Data) == 0 || len(img.Data) > 2*1024*1024 {
			t.Fatalf("unexpected image size for %s: %d", id, len(img.Data))
		}
		if prev != nil && bytes.Equal(prev, img.Data) {
			t.Fatalf("synthetic images are not distinct for %s", id)
		}
		prev = img.Data
		cfg, format, err := image.DecodeConfig(bytes.NewReader(img.Data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			t.Fatalf("image %s not decodable: %v", id, err)
		}
		if format == "png" && img.MIME != "image/png" {
			t.Fatalf("png mime mismatch: %q", img.MIME)
		}
		if format == "jpeg" && img.MIME != "image/jpeg" {
			t.Fatalf("jpeg mime mismatch: %q", img.MIME)
		}
		formats[format]++
		// Full decode (not just config) proves real pixel payloads.
		if _, err := png.Decode(bytes.NewReader(img.Data)); err != nil {
			if _, jerr := jpeg.Decode(bytes.NewReader(img.Data)); jerr != nil {
				t.Fatalf("image %s failed full decode: png=%v jpeg=%v", id, err, jerr)
			}
		}
		// Repeated reads are deterministic.
		again, err := b.ReadDecryptedImage(context.Background(), "acct", id, "talker", 0)
		if err != nil || !bytes.Equal(again.Data, img.Data) {
			t.Fatalf("image %s not deterministic", id)
		}
	}
	if formats["png"] == 0 || formats["jpeg"] == 0 {
		t.Fatalf("expected both PNG and JPEG synthetic payloads, got %v", formats)
	}
}

func TestV181NativeWireMarkerParsingAndOrdering(t *testing.T) {
	// Correct order: img_1 line 1, img_2 line 3 paired with two image parts.
	good := []byte(`[{"type":"text","text":"#1 [对方: 甲]: [附图 img_1]\n#2 [对方: 甲]: 请提交\n#3 [对方: 甲]: [附图 img_2]"},{"type":"text","text":"[附图 img_1 — 对应消息 #1]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}},{"type":"text","text":"[附图 img_2 — 对应消息 #3]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,BBBB"}}]`)
	text, markers, urls, unpaired := parseFixtureUserContent(json.RawMessage(good))
	if !strings.Contains(text, "[附图 img_1]") || !strings.Contains(text, "[附图 img_2]") {
		t.Fatalf("digest text missing markers: %q", text)
	}
	if unpaired != 0 || len(markers) != 2 || len(urls) != 2 {
		t.Fatalf("parsed markers=%+v urls=%v unpaired=%d", markers, urls, unpaired)
	}
	if markers[0].Tag != "img_1" || markers[0].LineNum != 1 || markers[1].Tag != "img_2" || markers[1].LineNum != 3 {
		t.Fatalf("marker pairs = %+v", markers)
	}
	fx := CaseFixture{
		RequireImageCount:      2,
		RequireImageOrder:      []string{"img_1", "img_2"},
		RequireImageLines:      []int{1, 3},
		RequireDistinctImages:  true,
		RequireDecodableImages: false,
	}
	if !fixtureImageRequirementsMet(fx, fixtureRequest{Markers: markers, ImageURLs: urls, Unpaired: unpaired}) {
		t.Fatal("valid native wire format did not satisfy fixture constraints")
	}

	// Swapped order (img_2 before img_1) must be rejected by order/line checks.
	swapped := []byte(`[{"type":"text","text":"digest"},{"type":"text","text":"[附图 img_2 — 对应消息 #3]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,BBBB"}},{"type":"text","text":"[附图 img_1 — 对应消息 #1]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]`)
	_, markers2, urls2, unpaired2 := parseFixtureUserContent(json.RawMessage(swapped))
	req2 := fixtureRequest{Markers: markers2, ImageURLs: urls2, Unpaired: unpaired2}
	if fixtureImageRequirementsMet(fx, req2) {
		t.Fatal("swapped image order wrongly satisfied fixture constraints")
	}
	// Unpaired image (missing binder marker) must fail pairing checks.
	unpairedRaw := []byte(`[{"type":"text","text":"digest"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]`)
	_, markers3, urls3, unpaired3 := parseFixtureUserContent(json.RawMessage(unpairedRaw))
	req3 := fixtureRequest{Markers: markers3, ImageURLs: urls3, Unpaired: unpaired3}
	if unpaired3 != 1 || fixtureImageRequirementsMet(fx, req3) {
		t.Fatalf("unpaired image accepted: unpaired=%d markers=%+v", unpaired3, markers3)
	}
	// Duplicate image payloads violate distinct-images.
	dupRaw := []byte(`[{"type":"text","text":"digest"},{"type":"text","text":"[附图 img_1 — 对应消息 #1]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}},{"type":"text","text":"[附图 img_2 — 对应消息 #2]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]`)
	_, markers4, urls4, unpaired4 := parseFixtureUserContent(json.RawMessage(dupRaw))
	req4 := fixtureRequest{Markers: markers4, ImageURLs: urls4, Unpaired: unpaired4}
	if fixtureImageRequirementsMet(fx, req4) {
		t.Fatal("duplicate image payloads satisfied distinct-images constraint")
	}
	// Real decodable synthetic payloads satisfy decodable constraints.
	img, err := (&synthBackend{}).ReadDecryptedImage(context.Background(), "acct", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "talker", 0)
	if err != nil {
		t.Fatal(err)
	}
	url := "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
	if !decodableDataURL(url) {
		t.Fatalf("synthetic payload not recognized as decodable data URL")
	}
	if decodableDataURL("data:image/png;base64,not-real-image") {
		t.Fatal("fake payload accepted as decodable")
	}
}

func TestV181NativeGoldenCasesPresentAndPass(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	casesDir := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "eval", "cases")
	cases, err := loadCases(casesDir)
	if err != nil {
		t.Fatalf("loadCases: %v", err)
	}
	native := map[string]EvalCase{}
	for _, c := range cases {
		if strings.HasPrefix(c.ID, "native_image_") {
			native[c.ID] = c
		}
	}
	for _, id := range []string{
		"native_image_demo_ignored",
		"native_image_blocker_with_text",
		"native_image_notice_1on1",
		"native_image_code_only_ignored",
		"native_image_multi_order",
	} {
		c, ok := native[id]
		if !ok {
			t.Fatalf("missing native eval case %s", id)
		}
		if !c.VisionEnabled || strings.TrimSpace(c.VisionModel) != "" {
			t.Fatalf("case %s must use native routing (vision_enabled + empty vision_model)", id)
		}
		out := runCase(context.Background(), c, evalRunOptions{Live: false})
		if !out.Passed {
			t.Fatalf("native case %s failed: %+v", id, out)
		}
		if out.SessionsFailed != 0 {
			t.Fatalf("native case %s failed sessions: %+v", id, out)
		}
	}
}
