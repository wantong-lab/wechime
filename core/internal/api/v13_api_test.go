package api

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func apiMD5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func apiTestJPEG(n int) []byte {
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

func apiPKCS7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - len(data)%blockSize
	out := append([]byte(nil), data...)
	for i := 0; i < pad; i++ {
		out = append(out, byte(pad))
	}
	return out
}

func apiAESECBEncrypt(t *testing.T, key, plain []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key[:16])
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	out := make([]byte, len(plain))
	for off := 0; off < len(plain); off += 16 {
		block.Encrypt(out[off:off+16], plain[off:off+16])
	}
	return out
}

// apiBuildDat builds a WeChat V1/V2 container around image using the same
// layout as the production decoder (PKCS7 AES part + plaintext middle + XOR tail).
func apiBuildDat(t *testing.T, magic, key, image []byte, aesPlainLen int, xorKey byte) []byte {
	t.Helper()
	if aesPlainLen <= 0 || aesPlainLen >= len(image) {
		t.Fatalf("invalid aesPlainLen %d", aesPlainLen)
	}
	enc := apiAESECBEncrypt(t, key, apiPKCS7Pad(image[:aesPlainLen], 16))
	rest := image[aesPlainLen:]
	mid := len(rest) / 2
	rawPart := rest[:mid]
	xorPlain := rest[mid:]
	xorPart := make([]byte, len(xorPlain))
	for i, b := range xorPlain {
		xorPart[i] = b ^ xorKey
	}
	header := make([]byte, 15)
	copy(header[:6], magic)
	binary.LittleEndian.PutUint32(header[6:10], uint32(aesPlainLen))
	binary.LittleEndian.PutUint32(header[10:14], uint32(len(xorPart)))
	out := append(header, enc...)
	out = append(out, rawPart...)
	out = append(out, xorPart...)
	return out
}

func writeAPIRequest(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func apiAttachDir(env *testEnv) string {
	return filepath.Join(env.acc.AccountDir, "msg", "attach")
}

func apiImageDir(env *testEnv, talker string, ts int64) string {
	return filepath.Join(apiAttachDir(env), apiMD5Hex(talker), time.Unix(ts, 0).Format("2006-01"), "Img")
}

func TestWeChatImageKeyAndStatusAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})

	// Initial status exposes the new fields with safe defaults.
	status, raw, body := env.request(http.MethodGet, "/v1/wechat/status", nil)
	if status != http.StatusOK {
		t.Fatalf("status: %d %s", status, raw)
	}
	if body["image_key_set"] != false || body["image_key_masked"] != "" || body["attach_dir_present"] != false {
		t.Fatalf("initial image status = %v", body)
	}
	// attach_dir_present flips once msg/attach exists.
	if err := os.MkdirAll(apiAttachDir(env), 0o700); err != nil {
		t.Fatal(err)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/wechat/status", nil)
	if body["attach_dir_present"] != true || body["image_key_set"] != false {
		t.Fatalf("status with attach dir = %v", body)
	}

	// Invalid key inputs are rejected without echoing key material.
	for _, bad := range []string{"", "short", "0123456789abcde", "0123456789abcd\x01f", "contains\u4e2d\u6587key"} {
		status, raw, body = env.request(http.MethodPost, "/v1/wechat/image-key", map[string]any{
			"aes_key": bad, "wxid": env.acc.Wxid,
		})
		if status != http.StatusBadRequest || body["ok"] != false {
			t.Fatalf("bad key %q: %d %s", bad, status, raw)
		}
		if bad != "" && strings.Contains(string(raw), bad) {
			t.Fatalf("bad key response echoed secret: %s", raw)
		}
	}

	// Valid key with zero V2 samples: accepted with verified=false.
	key1 := "0123456789abcdef"
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/image-key", map[string]any{
		"aes_key": key1, "wxid": env.acc.Wxid,
	})
	if status != http.StatusOK || body["ok"] != true || body["verified"] != false ||
		body["sample_count"] != float64(0) || body["wxid"] != env.acc.Wxid {
		t.Fatalf("no-sample image key: %d %s", status, raw)
	}
	if body["image_key_masked"] != "0123****cdef" {
		t.Fatalf("masked image key = %v", body["image_key_masked"])
	}
	if strings.Contains(string(raw), key1) {
		t.Fatalf("image key response leaked raw key: %s", raw)
	}
	stored, err := env.mem.GetWeChatImageKey(context.Background(), env.acc.Wxid)
	if err != nil || stored != key1 {
		t.Fatalf("stored image key = %q %v, want %q", stored, err, key1)
	}

	// Status reflects the configured key.
	_, raw, body = env.request(http.MethodGet, "/v1/wechat/status", nil)
	if body["image_key_set"] != true || body["image_key_masked"] != "0123****cdef" || body["attach_dir_present"] != true {
		t.Fatalf("status after image key = %v", body)
	}
	if strings.Contains(string(raw), key1) {
		t.Fatalf("status leaked raw image key: %s", raw)
	}

	// Add a V2 sample so verification becomes active.
	key2 := "abcdef0123456789"
	v2ID := strings.Repeat("42", 16)
	imgDir := apiImageDir(env, testFriendA, env.now.Unix())
	writeAPIRequest(t, filepath.Join(imgDir, v2ID+".dat"),
		apiBuildDat(t, []byte{0x07, 0x08, 'V', '2', 0x08, 0x07}, []byte(key2), apiTestJPEG(72), 20, 0))

	// Wrong key is rejected (400) and does not overwrite the stored key.
	wrongKey := "fedcba9876543210"
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/image-key", map[string]any{
		"aes_key": wrongKey, "wxid": env.acc.Wxid,
	})
	if status != http.StatusBadRequest || body["ok"] != false {
		t.Fatalf("wrong image key: %d %s", status, raw)
	}
	if strings.Contains(string(raw), wrongKey) {
		t.Fatalf("wrong key response leaked key: %s", raw)
	}
	if stored, _ := env.mem.GetWeChatImageKey(context.Background(), env.acc.Wxid); stored != key1 {
		t.Fatalf("rejected key overwrote stored key: %q", stored)
	}

	// Correct key verifies against the V2 sample.
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/image-key", map[string]any{
		"aes_key": key2, "wxid": env.acc.Wxid,
	})
	if status != http.StatusOK || body["ok"] != true || body["verified"] != true || body["sample_count"] != float64(1) {
		t.Fatalf("verified image key: %d %s", status, raw)
	}
	if strings.Contains(string(raw), key2) {
		t.Fatalf("verified response leaked raw key: %s", raw)
	}
	if stored, _ := env.mem.GetWeChatImageKey(context.Background(), env.acc.Wxid); stored != key2 {
		t.Fatalf("stored key after verify = %q, want %q", stored, key2)
	}
}

func TestWeChatImageEndpoint(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	ts := env.now.Unix()
	imgDir := apiImageDir(env, testFriendA, ts)

	// Plaintext image: _h.dat preference beats lower-priority .dat.
	plainID := strings.Repeat("a1", 16)
	jpeg := apiTestJPEG(80)
	writeAPIRequest(t, filepath.Join(imgDir, plainID+"_h.dat"), jpeg)
	writeAPIRequest(t, filepath.Join(imgDir, plainID+".dat"), []byte("not the preferred file"))
	status, raw, body := env.request(http.MethodGet,
		"/v1/wechat/images/"+plainID+"?talker="+testFriendA+"&ts="+strconvI64(ts), nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("plaintext image: %d %s", status, raw)
	}
	if body["format"] != "jpg" || body["mime"] != "image/jpeg" || body["encryption"] != "plaintext" ||
		body["size"] != float64(len(jpeg)) || body["id"] != plainID {
		t.Fatalf("plaintext image metadata = %v", body)
	}
	decoded, err := base64.StdEncoding.DecodeString(body["data_base64"].(string))
	if err != nil || !bytes.Equal(decoded, jpeg) {
		t.Fatalf("data_base64 mismatch: %v len=%d", err, len(decoded))
	}
	if strings.Contains(string(raw), env.acc.AccountDir) || strings.Contains(string(raw), apiAttachDir(env)) {
		t.Fatalf("image response leaked local path: %s", raw)
	}

	// Without talker the bounded walk still resolves the image.
	status, raw, body = env.request(http.MethodGet,
		"/v1/wechat/images/"+plainID+"?ts="+strconvI64(ts), nil)
	if status != http.StatusOK || body["format"] != "jpg" {
		t.Fatalf("walk image lookup: %d %s", status, raw)
	}

	// V1 image needs no stored key.
	v1ID := strings.Repeat("a2", 16)
	v1Image := apiTestJPEG(64)
	writeAPIRequest(t, filepath.Join(imgDir, v1ID+".dat"),
		apiBuildDat(t, []byte{0x07, 0x08, 'V', '1', 0x08, 0x07}, []byte("cfcd208495d565ef"), v1Image, 20, 0x33))
	status, raw, body = env.request(http.MethodGet,
		"/v1/wechat/images/"+v1ID+"?talker="+testFriendA+"&ts="+strconvI64(ts), nil)
	if status != http.StatusOK || body["encryption"] != "v1" || body["format"] != "jpg" {
		t.Fatalf("v1 image: %d %s", status, raw)
	}
	decoded, _ = base64.StdEncoding.DecodeString(body["data_base64"].(string))
	if !bytes.Equal(decoded, v1Image) {
		t.Fatal("v1 decoded mismatch")
	}

	// V2 image: 422 until key is configured, then 200.
	key := "0123456789abcdef"
	v2ID := strings.Repeat("a3", 16)
	v2Image := apiTestJPEG(72)
	writeAPIRequest(t, filepath.Join(imgDir, v2ID+".dat"),
		apiBuildDat(t, []byte{0x07, 0x08, 'V', '2', 0x08, 0x07}, []byte(key), v2Image, 20, 0x44))
	imgPath := "/v1/wechat/images/" + v2ID + "?talker=" + testFriendA + "&ts=" + strconvI64(ts)
	status, raw, body = env.request(http.MethodGet, imgPath, nil)
	if status != http.StatusUnprocessableEntity || body["ok"] != false {
		t.Fatalf("v2 without key: %d %s", status, raw)
	}
	if strings.Contains(string(raw), env.acc.AccountDir) {
		t.Fatalf("v2 error leaked path: %s", raw)
	}
	if status, raw, _ := env.request(http.MethodPost, "/v1/wechat/image-key", map[string]any{
		"aes_key": key, "wxid": env.acc.Wxid,
	}); status != http.StatusOK {
		t.Fatalf("set image key: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodGet, imgPath, nil)
	if status != http.StatusOK || body["encryption"] != "v2" || body["format"] != "jpg" {
		t.Fatalf("v2 with key: %d %s", status, raw)
	}
	decoded, _ = base64.StdEncoding.DecodeString(body["data_base64"].(string))
	if !bytes.Equal(decoded, v2Image) {
		t.Fatal("v2 decoded mismatch")
	}

	// Invalid IDs / ts → 400, missing valid ID → 404.
	status, raw, _ = env.request(http.MethodGet, "/v1/wechat/images/not-a-valid-id", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("invalid image id status = %d %s", status, raw)
	}
	if strings.Contains(string(raw), env.acc.AccountDir) {
		t.Fatalf("invalid id error leaked path: %s", raw)
	}
	status, _, _ = env.request(http.MethodGet, "/v1/wechat/images/"+strings.Repeat("zz", 16), nil)
	if status != http.StatusBadRequest {
		t.Fatalf("non-hex id status = %d", status)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/images/"+strings.Repeat("b1", 16), nil)
	if status != http.StatusNotFound || body["ok"] != false {
		t.Fatalf("missing image: %d %s", status, raw)
	}
	status, _, _ = env.request(http.MethodGet, "/v1/wechat/images/"+plainID+"?ts=abc", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("invalid ts status = %d", status)
	}

	// Oversized raw .dat (>8 MiB) → 413.
	tooBigID := strings.Repeat("b2", 16)
	tooBigPath := filepath.Join(imgDir, tooBigID+".dat")
	writeAPIRequest(t, tooBigPath, []byte{0xFF})
	if err := os.Truncate(tooBigPath, 8*1024*1024+1); err != nil {
		t.Fatal(err)
	}
	status, raw, _ = env.request(http.MethodGet,
		"/v1/wechat/images/"+tooBigID+"?talker="+testFriendA+"&ts="+strconvI64(ts), nil)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized dat status = %d %s", status, raw)
	}

	// Decoded payload > 4 MiB (but file <= 8 MiB) → 413.
	largeID := strings.Repeat("b3", 16)
	large := make([]byte, 4*1024*1024+1)
	copy(large[:4], []byte{0xFF, 0xD8, 0xFF, 0xE0})
	writeAPIRequest(t, filepath.Join(imgDir, largeID+".dat"), large)
	status, raw, _ = env.request(http.MethodGet,
		"/v1/wechat/images/"+largeID+"?talker="+testFriendA+"&ts="+strconvI64(ts), nil)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized decoded image status = %d %s", status, raw)
	}
}

func strconvI64(n int64) string {
	// Local helper avoids importing strconv just for tests.
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func TestConfigVisionFieldsAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	status, raw, body := env.request(http.MethodGet, "/v1/config", nil)
	if status != http.StatusOK {
		t.Fatalf("get config: %d %s", status, raw)
	}
	if body["vision_enabled"] != false || body["vision_model"] != "" || body["vision_max_images_per_sync"] != float64(6) {
		t.Fatalf("default vision config = %v", body)
	}

	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"vision_enabled":             true,
		"vision_model":               " llava:7b ",
		"vision_max_images_per_sync": 4,
	})
	if status != http.StatusOK || body["vision_enabled"] != true || body["vision_model"] != "llava:7b" ||
		body["vision_max_images_per_sync"] != float64(4) {
		t.Fatalf("put vision config: %d %s", status, raw)
	}
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if body["vision_enabled"] != true || body["vision_model"] != "llava:7b" || body["vision_max_images_per_sync"] != float64(4) {
		t.Fatalf("persisted vision config = %v", body)
	}

	for _, bad := range []map[string]any{
		{"vision_max_images_per_sync": 0},
		{"vision_max_images_per_sync": 21},
		{"vision_max_images_per_sync": "four"},
		{"vision_model": strings.Repeat("x", 129)},
		{"vision_enabled": "yes"},
	} {
		status, raw, _ := env.request(http.MethodPut, "/v1/config", bad)
		if status != http.StatusBadRequest {
			t.Fatalf("invalid vision config %v: %d %s", bad, status, raw)
		}
	}
	// Failed updates must not alter persisted config.
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if body["vision_max_images_per_sync"] != float64(4) || body["vision_model"] != "llava:7b" {
		t.Fatalf("config changed after rejected update: %v", body)
	}
}

func TestWeChatImageWxgfFallbackAndUnsupported(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	ts := env.now.Unix()
	imgDir := apiImageDir(env, testFriendA, ts)
	key := "0123456789abcdef"
	v2Magic := []byte{0x07, 0x08, 'V', '2', 0x08, 0x07}
	wxgf := append([]byte("wxgf"), bytes.Repeat([]byte{0xAB}, 72)...)
	jpeg := apiTestJPEG(80)

	// V2 wxgf .dat + V2 JPEG _t.dat: API falls back to the sibling JPEG thumbnail.
	fallbackID := strings.Repeat("c1", 16)
	writeAPIRequest(t, filepath.Join(imgDir, fallbackID+".dat"),
		apiBuildDat(t, v2Magic, []byte(key), wxgf, 20, 0x44))
	writeAPIRequest(t, filepath.Join(imgDir, fallbackID+"_t.dat"),
		apiBuildDat(t, v2Magic, []byte(key), jpeg, 20, 0x44))
	status, raw, _ := env.request(http.MethodPost, "/v1/wechat/image-key", map[string]any{
		"aes_key": key, "wxid": env.acc.Wxid,
	})
	if status != http.StatusOK {
		t.Fatalf("set image key: %d %s", status, raw)
	}

	status, raw, body := env.request(http.MethodGet,
		"/v1/wechat/images/"+fallbackID+"?talker="+testFriendA+"&ts="+strconvI64(ts), nil)
	if status != http.StatusOK || body["ok"] != true || body["encryption"] != "v2" || body["format"] != "jpg" {
		t.Fatalf("wxgf fallback image: %d %s", status, raw)
	}
	decoded, err := base64.StdEncoding.DecodeString(body["data_base64"].(string))
	if err != nil || !bytes.Equal(decoded, jpeg) {
		t.Fatalf("wxgf fallback decoded mismatch: err=%v len=%d", err, len(decoded))
	}
	if strings.Contains(string(raw), env.acc.AccountDir) || strings.Contains(string(raw), apiAttachDir(env)) {
		t.Fatalf("wxgf fallback response leaked local path: %s", raw)
	}

	// Only a V2 wxgf .dat exists: 415 with an explicit unsupported-format error.
	wxgfOnlyID := strings.Repeat("c2", 16)
	writeAPIRequest(t, filepath.Join(imgDir, wxgfOnlyID+".dat"),
		apiBuildDat(t, v2Magic, []byte(key), wxgf, 20, 0x44))
	status, raw, body = env.request(http.MethodGet,
		"/v1/wechat/images/"+wxgfOnlyID+"?talker="+testFriendA+"&ts="+strconvI64(ts), nil)
	if status != http.StatusUnsupportedMediaType || body["ok"] != false ||
		body["error"] != "unsupported image format (wxgf)" {
		t.Fatalf("wxgf-only image: %d %s", status, raw)
	}
	if strings.Contains(string(raw), env.acc.AccountDir) || strings.Contains(string(raw), apiAttachDir(env)) {
		t.Fatalf("wxgf-only error leaked local path: %s", raw)
	}
}

func TestWeChatAutoImageKeyAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	ts := env.now.Unix()
	imgDir := apiImageDir(env, testFriendA, ts)

	code := "100000123"
	xorByte := byte(100000123 & 0xff)
	derivedKey := apiMD5Hex(code + env.acc.Wxid)[:16]

	// Place kvcomm file under <parent(wechatRoot)>/app_data/net/kvcomm/.
	wechatRoot := filepath.Dir(env.acc.AccountDir)
	kvcommDir := filepath.Join(filepath.Dir(wechatRoot), "app_data", "net", "kvcomm")
	writeAPIRequest(t, filepath.Join(kvcommDir, "key_"+code+"_0.statistic"), []byte("stat"))

	v2ID := strings.Repeat("b4", 16)
	v2Image := apiTestJPEG(88)
	writeAPIRequest(t, filepath.Join(imgDir, v2ID+"_t.dat"),
		apiBuildDat(t, []byte{0x07, 0x08, 'V', '2', 0x08, 0x07}, []byte(derivedKey), v2Image, 20, xorByte))

	status, raw, body := env.request(http.MethodPost, "/v1/wechat/image-key/auto", map[string]any{
		"wxid": env.acc.Wxid,
	})
	if status != http.StatusOK || body["ok"] != true || body["verified"] != true || body["method"] != "offline_kvcomm" {
		t.Fatalf("auto image key: %d %s", status, raw)
	}
	if strings.Contains(string(raw), derivedKey) {
		t.Fatalf("auto image key response leaked raw key: %s", raw)
	}
	masked, _ := body["image_key_masked"].(string)
	if !strings.Contains(masked, "****") {
		t.Fatalf("expected masked key, got %q", masked)
	}
	stored, err := env.mem.GetWeChatImageKey(context.Background(), env.acc.Wxid)
	if err != nil || stored != derivedKey {
		t.Fatalf("persisted key = %q %v, want %q", stored, err, derivedKey)
	}

	// Decoding the V2 image now returns 200 with exact JPEG bytes.
	status, raw, body = env.request(http.MethodGet,
		"/v1/wechat/images/"+v2ID+"?talker="+testFriendA+"&ts="+strconvI64(ts), nil)
	if status != http.StatusOK || body["encryption"] != "v2" || body["mime"] != "image/jpeg" {
		t.Fatalf("V2 image after auto-derive: %d %s", status, raw)
	}
	decoded, err := base64.StdEncoding.DecodeString(body["data_base64"].(string))
	if err != nil || !bytes.Equal(decoded, v2Image) {
		t.Fatalf("V2 decoded bytes mismatch: err=%v len=%d", err, len(decoded))
	}
}
