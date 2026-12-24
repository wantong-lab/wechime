package wechat

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/testutil"
)

func TestReaderScrubsImageXMLPayloads(t *testing.T) {
	id := strings.Repeat("5a", 16)
	base := int64(1798020000)
	acc, err := testutil.BuildSyntheticAccount(t.TempDir(), testutil.SyntheticAccountOptions{
		Wxid:              "wxid_image_xml",
		IncludePackedInfo: true,
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
		},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base, Type: 3,
				Content: "<?xml version=\"1.0\"?>\n<msg>\n\t<img aeskey=\"secret123\" md5=\"" + strings.ToUpper(id) + "\" /></msg>"},
			{Talker: testFriend, Seq: 2, Time: base + 10, Type: 3,
				Content: "<img aeskey=\"anothersecret\" md5=\"" + strings.ToUpper(id) + "\"/>"},
			{Talker: testFriend, Seq: 3, Time: base + 20, Type: 3,
				Content: "\ufeff  <?xml version=\"1.0\" encoding=\"UTF-8\"?><msg><img aeskey=\"bomsecret\"/></msg>"},
			{Talker: testFriend, Seq: 4, Time: base + 30, Type: 3,
				Content: "prefix <?xml version=\"1.0\"?><msg><img aeskey=\"nestedsecret\"/></msg>"},
		},
		Shard: 4,
	})
	if err != nil {
		t.Fatalf("build synthetic account: %v", err)
	}
	keys := &imageTestKeyStore{dbKeys: acc.Keys}
	svc := NewService(ServiceOptions{
		WeChatRoot:    acc.Root,
		DecryptedRoot: t.TempDir(),
		SnapshotRoot:  t.TempDir(),
		Keys:          keys,
		Page1Retries:  -1,
		RetryBackoff:  time.Millisecond,
	})
	ctx := context.Background()
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil || report == nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	msgs, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	bySeq := map[int64]Message{}
	for _, m := range msgs {
		bySeq[m.Seq] = m
		if m.Type != 3 || m.Content != "[图片]" {
			t.Fatalf("seq %d content = %q, want [图片]", m.Seq, m.Content)
		}
		lower := strings.ToLower(m.Content)
		if strings.Contains(lower, "aeskey") || strings.Contains(lower, "<?xml") || strings.Contains(lower, "<msg") {
			t.Fatalf("seq %d leaked raw image XML: %q", m.Seq, m.Content)
		}
	}
	if bySeq[1].ImageID != id || bySeq[2].ImageID != id {
		t.Fatalf("xml md5 image IDs = %q, %q; want %q", bySeq[1].ImageID, bySeq[2].ImageID, id)
	}
	if bySeq[3].ImageID != "" || bySeq[4].ImageID != "" {
		t.Fatalf("unexpected image IDs without md5: %q, %q", bySeq[3].ImageID, bySeq[4].ImageID)
	}

	// Context backtrace applies the same scrub (zero XML / aeskey leakage).
	res, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 1, 0, 0, 3)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	if len(res.Messages) != 4 {
		t.Fatalf("context message count = %d, want 4", len(res.Messages))
	}
	for _, m := range res.Messages {
		if m.MsgType != 3 || m.Content != "[图片]" {
			t.Fatalf("context seq %d content = %q, want [图片]", m.Seq, m.Content)
		}
		if strings.Contains(strings.ToLower(m.Content), "aeskey") || strings.Contains(m.Content, "<msg") {
			t.Fatalf("context seq %d leaked raw image XML: %q", m.Seq, m.Content)
		}
	}
}

func TestReaderImageIDsAndContextAvailability(t *testing.T) {
	id1 := strings.Repeat("ab", 16)
	id2 := strings.Repeat("cd", 16)
	id3 := strings.Repeat("ef", 16)
	base := int64(1798020000)
	acc, err := testutil.BuildSyntheticAccount(t.TempDir(), testutil.SyntheticAccountOptions{
		Wxid:              "wxid_image_reader",
		IncludePackedInfo: true,
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
		},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base, Type: 3, Content: "", PackedInfoData: "\x01img:" + strings.ToUpper(id1) + ";end"},
			{Talker: testFriend, Seq: 2, Time: base + 10, Type: 3, Content: `<msg><img md5="` + strings.ToUpper(id2) + `"/></msg>`},
			{Talker: testFriend, Seq: 3, Time: base + 20, Type: 3, Content: "图片说明文字", PackedInfoData: "role:image;id=" + id3},
			{Talker: testFriend, Seq: 4, Time: base + 30, Type: 1, Content: "明天提交报告"},
		},
		Shard: 4,
	})
	if err != nil {
		t.Fatalf("build synthetic account: %v", err)
	}
	keys := &imageTestKeyStore{dbKeys: acc.Keys}
	svc := NewService(ServiceOptions{
		WeChatRoot:    acc.Root,
		DecryptedRoot: t.TempDir(),
		SnapshotRoot:  t.TempDir(),
		Keys:          keys,
		Page1Retries:  -1,
		RetryBackoff:  time.Millisecond,
	})
	ctx := context.Background()
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil || report == nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	msgs, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	bySeq := map[int64]Message{}
	for _, m := range msgs {
		bySeq[m.Seq] = m
	}
	if m := bySeq[1]; m.Type != 3 || m.ImageID != id1 || m.Content != "[图片]" {
		t.Fatalf("seq1 packed image message = %+v", m)
	}
	if m := bySeq[2]; m.Type != 3 || m.ImageID != id2 || m.Content != "[图片]" {
		t.Fatalf("seq2 xml fallback image message = %+v", m)
	}
	if m := bySeq[3]; m.Type != 3 || m.ImageID != id3 || m.Content != "图片说明文字" {
		t.Fatalf("seq3 captioned image message = %+v", m)
	}
	if m := bySeq[4]; m.Type != 1 || m.ImageID != "" || m.Content != "明天提交报告" {
		t.Fatalf("seq4 text message = %+v", m)
	}

	month := time.Unix(base, 0).Format("2006-01")
	imgDir := filepath.Join(acc.AccountDir, "msg", "attach", md5Hex(testFriend), month, "Img")
	writeImageFile(t, filepath.Join(imgDir, id1+"_h.dat"), testJPEGImage(64))
	writeImageFile(t, filepath.Join(imgDir, id3+"_M.dat"), testJPEGImage(64))
	key := []byte("0123456789abcdef")
	v2Image := testJPEGImage(72)
	writeImageFile(t, filepath.Join(imgDir, id2+".dat"), buildV2Dat(t, SIG_V2, key, v2Image, 20, 0x44, 0))

	// V2 image is not marked available until an image key is configured.
	res, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 2, 0, 1, 1)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	ctxBySeq := map[int64]ContextMessage{}
	for _, m := range res.Messages {
		ctxBySeq[m.Seq] = m
	}
	if m := ctxBySeq[1]; m.MsgType != 3 || m.ImageID != id1 || !m.ImageAvailable {
		t.Fatalf("context seq1 image = %+v", m)
	}
	if m := ctxBySeq[2]; m.MsgType != 3 || m.ImageID != id2 || m.ImageAvailable {
		t.Fatalf("context seq2 V2 without key = %+v", m)
	}
	if m := ctxBySeq[3]; m.MsgType != 3 || m.ImageID != id3 || !m.ImageAvailable || m.Content != "图片说明文字" {
		t.Fatalf("context seq3 image = %+v", m)
	}

	_ = keys.SetWeChatImageKey(ctx, acc.Wxid, string(key))
	res, err = svc.GetContextAround(ctx, acc.Wxid, testFriend, 2, 0, 1, 1)
	if err != nil {
		t.Fatalf("GetContextAround with key: %v", err)
	}
	for _, m := range res.Messages {
		if m.Seq == 2 && (!m.ImageAvailable || m.ImageID != id2) {
			t.Fatalf("context seq2 V2 with key = %+v", m)
		}
	}
	// Verify the image is actually decryptable through the service too.
	img, err := svc.ReadDecryptedImage(ctx, acc.Wxid, id2, testFriend, base+10)
	if err != nil {
		t.Fatalf("ReadDecryptedImage V2: %v", err)
	}
	if img.Encryption != ImageEncryptionV2 || img.Format != "jpg" {
		t.Fatalf("V2 decoded = %+v", img)
	}
}
