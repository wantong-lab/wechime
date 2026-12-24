package pipeline

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/wechat"
)

func TestV153BuildDigestGroupMentionTags(t *testing.T) {
	msgs := []wechat.Message{
		{Time: 1798050000, Content: "普通讨论", SenderName: "张三"},
		{Time: 1798050010, Content: "请李四跟进", SenderName: "张三", AtOthers: "李四"},
		{Time: 1798050020, Content: "请你确认", SenderName: "王工", AtSelf: true, AtOthers: "李四"},
		{Time: 1798050030, Content: "全体注意", SenderName: "王工", AtAll: true, AtOthers: "李四"},
		{Time: 1798050040, Content: "我也说一句", SenderName: "", IsSelf: true},
	}
	digest := BuildDigest("项目群", true, msgs)
	wants := []string{
		"[对方: 张三]: 普通讨论",
		"[对方: 张三] [仅@他人: 李四]: 请李四跟进",
		"[对方: 王工] [@了我]: 请你确认",
		"[对方: 王工] [@所有人]: 全体注意",
		"[我]: 我也说一句",
	}
	for _, want := range wants {
		if !strings.Contains(digest, want) {
			t.Errorf("digest missing %q:\n%s", want, digest)
		}
	}
	// AtSelf must win over AtAll/AtOthers, and AtAll over AtOthers.
	if strings.Contains(digest, "[ @") {
		t.Fatalf("unexpected spacing in mention tags:\n%s", digest)
	}
	lines := strings.Split(digest, "\n")
	for _, line := range lines {
		if strings.Contains(line, "请你确认") && strings.Contains(line, "[仅@他人") {
			t.Errorf("AtSelf message misclassified as others-only: %s", line)
		}
		if strings.Contains(line, "全体注意") && strings.Contains(line, "[仅@他人") {
			t.Errorf("AtAll message misclassified as others-only: %s", line)
		}
	}
	// Group tags never leak into private chat digests.
	privateDigest := BuildDigest("私聊", false, msgs)
	for _, tag := range []string{"[@了我]", "[@所有人]", "[仅@他人:"} {
		if strings.Contains(privateDigest, tag) {
			t.Errorf("private digest contains group tag %q:\n%s", tag, privateDigest)
		}
	}
}

type aliasAwareBackend struct {
	*fakeBackend
	aliases    []string
	aliasCalls atomic.Int64
}

func (a *aliasAwareBackend) SelfAliases(ctx context.Context, wxid, talkerID string) []string {
	a.aliasCalls.Add(1)
	return append([]string(nil), a.aliases...)
}

func TestV153OrchestratorGroupOwnershipFields(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()

	const groupTalker = "234567@chatroom"
	groupMsgs := make([]wechat.Message, 0, 30)
	for i := 1; i <= 30; i++ {
		ts := base + int64(i)
		switch {
		case i == 10 || i == 29:
			groupMsgs = append(groupMsgs, wechat.Message{
				Seq: int64(i), Time: ts, Type: 1, IsSelf: true,
				Content: fmt.Sprintf("我来负责整理第%d批材料", i),
			})
		case i == 3:
			groupMsgs = append(groupMsgs, wechat.Message{
				Seq: int64(i), Time: ts, Type: 1, Sender: "wxid_wang", SenderName: "王工",
				Content: "请你确认方案细节", AtSelf: true,
			})
		case i == 4:
			groupMsgs = append(groupMsgs, wechat.Message{
				Seq: int64(i), Time: ts, Type: 1, Sender: "wxid_wang", SenderName: "王工",
				Content: "全体成员请查看明早通知", AtAll: true,
			})
		case i == 2:
			groupMsgs = append(groupMsgs, wechat.Message{
				Seq: int64(i), Time: ts, Type: 1, Sender: "wxid_zhang", SenderName: "张三",
				Content: "请李四跟进验收材料", AtOthers: "李四",
			})
		case i == 26:
			groupMsgs = append(groupMsgs, wechat.Message{
				Seq: int64(i), Time: ts, Type: 1, Sender: "wxid_zhang", SenderName: "张三",
				Content: "请王五补交测试记录", AtOthers: "王五",
			})
		default:
			groupMsgs = append(groupMsgs, wechat.Message{
				Seq: int64(i), Time: ts, Type: 1, Sender: "wxid_zhang", SenderName: "张三",
				Content: fmt.Sprintf("进度同步第%d条，明天评审", i),
			})
		}
	}
	privateMsgs := []wechat.Message{
		{Seq: 1, Time: base + 1, Type: 1, Sender: "wxid_friend", SenderName: "小明", Content: "明天上午提交材料，来自私聊"},
		{Seq: 2, Time: base + 2, Type: 1, IsSelf: true, Content: "收到，我来准备私聊事项"},
	}
	sessions := []wechat.Session{
		{Username: groupTalker, DisplayName: "项目群", IsGroup: true, LastTimestamp: base + 30},
		{Username: "wxid_friend", DisplayName: "小明", IsGroup: false, LastTimestamp: base + 2},
	}
	backend := &aliasAwareBackend{
		fakeBackend: newFakeBackend(sessions, map[string][]wechat.Message{
			groupTalker:   groupMsgs,
			"wxid_friend": privateMsgs,
		}),
		aliases: []string{"皖桐", "我的备注"},
	}
	ext := &fakeExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, _ := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if calls := backend.aliasCalls.Load(); calls != 1 {
		t.Fatalf("SelfAliases called %d times, want once per group session", calls)
	}
	ext.mu.Lock()
	calls := append([]llm.ExtractRequest(nil), ext.calls...)
	ext.mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("extractor calls = %d, want 3 (2 group batches + 1 private)", len(calls))
	}
	groupCalls := 0
	groupSelfMsgs, groupAtSelf, groupAtAll := 0, 0, 0
	sawBatchTwoFlags := false
	for _, req := range calls {
		switch {
		case strings.Contains(req.Digest, "项目群（群聊）"):
			groupCalls++
			if !req.IsGroup {
				t.Errorf("group extract request IsGroup = false")
			}
			if len(req.SelfNames) != 2 || req.SelfNames[0] != "皖桐" || req.SelfNames[1] != "我的备注" {
				t.Errorf("group SelfNames = %v", req.SelfNames)
			}
			groupSelfMsgs += req.SelfMsgCount
			groupAtSelf += req.AtSelfCount
			groupAtAll += req.AtAllCount
			if strings.Contains(req.Digest, "请王五补交测试记录") {
				sawBatchTwoFlags = true
				// Second batch has AtOthers/self only; mention counters reset per batch.
				if req.AtSelfCount != 0 || req.AtAllCount != 0 {
					t.Errorf("second batch mention counts = atSelf:%d atAll:%d", req.AtSelfCount, req.AtAllCount)
				}
				if req.SelfMsgCount != 1 {
					t.Errorf("second batch self count = %d, want 1", req.SelfMsgCount)
				}
				if !strings.Contains(req.Digest, "[仅@他人: 王五]") {
					t.Errorf("second batch missing AtOthers tag:\n%s", req.Digest)
				}
			}
		case strings.Contains(req.Digest, "小明（私聊）"):
			if req.IsGroup {
				t.Errorf("private extract request IsGroup = true")
			}
			if len(req.SelfNames) != 0 || req.AtSelfCount != 0 || req.AtAllCount != 0 {
				t.Errorf("private extract request leaked group fields: %+v", req)
			}
			if req.SelfMsgCount != 1 {
				t.Errorf("private extract request self count = %d, want 1", req.SelfMsgCount)
			}
		default:
			t.Errorf("unexpected extract request digest:\n%s", req.Digest)
		}
	}
	if groupCalls != 2 {
		t.Fatalf("group extract calls = %d, want 2", groupCalls)
	}
	if !sawBatchTwoFlags {
		t.Fatal("second group batch was not observed")
	}
	if groupSelfMsgs != 2 || groupAtSelf != 1 || groupAtAll != 1 {
		t.Fatalf("group totals self=%d atSelf=%d atAll=%d, want 2/1/1", groupSelfMsgs, groupAtSelf, groupAtAll)
	}
}
