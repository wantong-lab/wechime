package pipeline

import (
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

type visionTestBackend struct {
	*fakeBackend
	mu        sync.Mutex
	images    map[string]*wechat.DecodedImage
	errs      map[string]error
	readCalls []string
}

func newVisionTestBackend(sessions []wechat.Session, messages map[string][]wechat.Message) *visionTestBackend {
	return &visionTestBackend{
		fakeBackend: newFakeBackend(sessions, messages),
		images:      map[string]*wechat.DecodedImage{},
		errs:        map[string]error{},
	}
}

func (b *visionTestBackend) ReadDecryptedImage(ctx context.Context, wxid, imageID, talkerID string, ts int64) (*wechat.DecodedImage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.readCalls = append(b.readCalls, imageID)
	if err := b.errs[imageID]; err != nil {
		return nil, err
	}
	img, ok := b.images[imageID]
	if !ok || img == nil {
		return nil, wechat.ErrImageNotFound
	}
	cp := *img
	cp.Data = append([]byte(nil), img.Data...)
	return &cp, nil
}

func (b *visionTestBackend) reads() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.readCalls...)
}

func (b *visionTestBackend) putImage(id string, img *wechat.DecodedImage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.images[id] = img
}

func (b *visionTestBackend) putErr(id string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.errs[id] = err
}

type visionTestExtractor struct {
	mu         sync.Mutex
	textCalls  []llm.ExtractRequest
	imageCalls []llm.ImageExtractRequest
	textReply  func(llm.ExtractRequest) ([]llm.TaskSuggestion, error)
	imageReply func(llm.ImageExtractRequest) ([]llm.TaskSuggestion, error)
}

func (e *visionTestExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	e.mu.Lock()
	e.textCalls = append(e.textCalls, req)
	reply := e.textReply
	e.mu.Unlock()
	if reply != nil {
		return reply(req)
	}
	return []llm.TaskSuggestion{}, nil
}

func (e *visionTestExtractor) ExtractFromImage(ctx context.Context, req llm.ImageExtractRequest) ([]llm.TaskSuggestion, error) {
	e.mu.Lock()
	e.imageCalls = append(e.imageCalls, req)
	reply := e.imageReply
	e.mu.Unlock()
	if reply != nil {
		return reply(req)
	}
	return []llm.TaskSuggestion{}, nil
}

func (e *visionTestExtractor) imageRequests() []llm.ImageExtractRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]llm.ImageExtractRequest(nil), e.imageCalls...)
}

func (e *visionTestExtractor) textRequestCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.textCalls)
}

func TestVisionDisabledByDefaultSkipsImageWork(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	imgID := "11111111111111111111111111111111"
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 1}}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgID},
		},
	}
	backend := newVisionTestBackend(sessions, messages)
	backend.putImage(imgID, &wechat.DecodedImage{Data: []byte("image-bytes"), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	ext := &visionTestExtractor{imageReply: func(req llm.ImageExtractRequest) ([]llm.TaskSuggestion, error) {
		t.Fatal("ExtractFromImage must not be called when vision is disabled")
		return nil, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	if cfg.VisionEnabled {
		t.Fatal("vision must default disabled")
	}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if len(backend.reads()) != 0 {
		t.Fatalf("image reads = %v, want none", backend.reads())
	}
	if len(ext.imageRequests()) != 0 || ext.textRequestCount() != 0 {
		t.Fatalf("unexpected LLM calls: image=%d text=%d", len(ext.imageRequests()), ext.textRequestCount())
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks = %v %v", tasks, err)
	}
	// Session watermark still advances past the filtered image message.
	wm, err := st.GetWatermark(context.Background(), "acct1", "talkerA")
	if err != nil || wm == nil || wm.LastSeq != 1 || wm.LastTS != base {
		t.Fatalf("watermark = %+v %v", wm, err)
	}
}

func TestVisionEnabledBudgetNoiseDedupAndSourceAnchor(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	const (
		imgA    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		imgB    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		imgFail = "ffffffffffffffffffffffffffffffff"
		imgC    = "cccccccccccccccccccccccccccccccc"
		imgE    = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	)
	sessions := []wechat.Session{
		{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 12},
		{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: base + 20},
		{Username: "talkerC", DisplayName: "C联系人", LastTimestamp: base + 30},
	}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 10, Time: base + 10, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "王工"},
			{Seq: 11, Time: base + 11, Type: 3, Content: "[图片]", ImageID: imgB, Sender: "王工"},
			{Seq: 12, Time: base + 12, Type: 3, Content: "[图片]", ImageID: imgFail, Sender: "王工"},
		},
		"talkerB": {
			{Seq: 1, Time: base + 20, Type: 3, Content: "[图片]", ImageID: imgC, Sender: "李工"},
		},
		"talkerC": {
			{Seq: 1, Time: base + 30, Type: 3, Content: "[图片]", ImageID: imgE, Sender: "赵工"},
		},
	}
	dataA := []byte("image-A-bytes")
	dataC := []byte("image-C-bytes")
	oversized := make([]byte, 2*1024*1024+1)
	backend := newVisionTestBackend(sessions, messages)
	backend.putImage(imgA, &wechat.DecodedImage{Data: dataA, Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	backend.putImage(imgB, &wechat.DecodedImage{Data: oversized, Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	backend.putErr(imgFail, wechat.ErrImageNotFound)
	backend.putImage(imgC, &wechat.DecodedImage{Data: dataC, Format: "png", MIME: "image/png", Encryption: "v1"})
	backend.putImage(imgE, &wechat.DecodedImage{Data: []byte("image-E-bytes"), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})

	ext := &visionTestExtractor{imageReply: func(req llm.ImageExtractRequest) ([]llm.TaskSuggestion, error) {
		switch req.ImageBase64 {
		case base64.StdEncoding.EncodeToString(dataA):
			return []llm.TaskSuggestion{
				{Title: "提交实验报告", Detail: "周五前", Deadline: "2026-12-25", Priority: "high"},
				{Title: "拼多多广告", Detail: "", Deadline: "", Priority: "low"},
				{Title: "提交实验报告", Detail: "重复", Deadline: "2026-12-25", Priority: "normal"},
				{Title: "无关事项", Detail: "含有广告字样", Deadline: "", Priority: "normal"},
			}, nil
		case base64.StdEncoding.EncodeToString(dataC):
			return []llm.TaskSuggestion{
				{Title: "准备答辩PPT", Detail: "下周一前", Deadline: "2026-12-28", Priority: "normal"},
			}, nil
		default:
			t.Fatalf("unexpected vision request base64 %q", req.ImageBase64)
			return nil, nil
		}
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.VisionEnabled = true
	cfg.VisionMaxImagesPerSync = 2
	cfg.NoiseKeywords = []string{"广告"}
	cfg.LLMMaxConcurrency = 1 // deterministic worker scheduling

	sink := &recordingSink{}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, sink)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}

	// imgB (oversized) and imgFail (read error) are skipped silently; imgE is
	// never read because the sync-wide budget of 2 is exhausted by imgA/imgC.
	reads := backend.reads()
	if len(reads) != 4 || reads[0] != imgA || reads[1] != imgB || reads[2] != imgFail || reads[3] != imgC {
		t.Fatalf("image reads = %v, want [%s %s %s %s]", reads, imgA, imgB, imgFail, imgC)
	}
	reqs := ext.imageRequests()
	if len(reqs) != 2 {
		t.Fatalf("vision LLM calls = %d, want 2", len(reqs))
	}
	if reqs[0].SessionName != "A联系人" || reqs[0].SenderName != "王工" ||
		reqs[0].MIMEType != "image/jpeg" || reqs[0].Strictness != "balanced" || reqs[0].Now != now {
		t.Fatalf("first vision request = %+v", reqs[0])
	}
	if reqs[0].ImageBase64 != base64.StdEncoding.EncodeToString(dataA) {
		t.Fatalf("first vision image payload mismatch")
	}
	if reqs[1].SessionName != "B联系人" || reqs[1].SenderName != "李工" ||
		reqs[1].MIMEType != "image/png" || reqs[1].ImageBase64 != base64.StdEncoding.EncodeToString(dataC) {
		t.Fatalf("second vision request = %+v", reqs[1])
	}
	if ext.textRequestCount() != 0 {
		t.Fatalf("text LLM calls = %d, want 0", ext.textRequestCount())
	}

	if res.SessionsFailed != 0 || res.TasksCreated != 2 || res.TasksDeduplicated != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	byTitle := map[string]store.Task{}
	for _, task := range tasks {
		byTitle[task.Title] = task
	}
	if len(tasks) != 2 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if _, ok := byTitle["拼多多广告"]; ok {
		t.Fatal("noise keyword title was not filtered")
	}
	if _, ok := byTitle["无关事项"]; ok {
		t.Fatal("noise keyword detail was not filtered")
	}
	taskA, ok := byTitle["提交实验报告"]
	if !ok {
		t.Fatalf("taskA missing: %v", tasks)
	}
	if taskA.SourceTalker != "talkerA" || taskA.SourceSeq != 10 || taskA.SourceTime != base+10 || taskA.Priority != "high" {
		t.Fatalf("taskA source anchor = %+v", taskA)
	}
	taskC, ok := byTitle["准备答辩PPT"]
	if !ok {
		t.Fatalf("taskC missing: %v", tasks)
	}
	if taskC.SourceTalker != "talkerB" || taskC.SourceSeq != 1 || taskC.SourceTime != base+20 {
		t.Fatalf("taskC source anchor = %+v", taskC)
	}
	// Watermarks advance for all sessions, including talkerC whose image was
	// skipped once the sync-wide budget was exhausted.
	for talker, want := range map[string]struct {
		seq int64
		ts  int64
	}{
		"talkerA": {12, base + 12},
		"talkerB": {1, base + 20},
		"talkerC": {1, base + 30},
	} {
		wm, werr := st.GetWatermark(context.Background(), "acct1", talker)
		if werr != nil || wm == nil || wm.LastSeq != want.seq || wm.LastTS != want.ts {
			t.Fatalf("watermark %s = %+v %v, want seq=%d ts=%d", talker, wm, werr, want.seq, want.ts)
		}
	}
}

func TestVisionLLMFailurePreservesWatermark(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	imgID := "dddddddddddddddddddddddddddddddd"
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgID}},
	}
	backend := newVisionTestBackend(sessions, messages)
	backend.putImage(imgID, &wechat.DecodedImage{Data: []byte("image-data"), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	ext := &visionTestExtractor{imageReply: func(req llm.ImageExtractRequest) ([]llm.TaskSuggestion, error) {
		return nil, errors.New("vision backend unavailable")
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.VisionEnabled = true
	cfg.VisionMaxImagesPerSync = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 1 || res.TasksCreated != 0 {
		t.Fatalf("sync result = %+v", res)
	}
	wm, err := st.GetWatermark(context.Background(), "acct1", "talkerA")
	if err != nil {
		t.Fatal(err)
	}
	if wm != nil && (wm.LastSeq != 0 || wm.LastTS != 0) {
		t.Fatalf("watermark advanced after vision failure: %+v", wm)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks = %v %v", tasks, err)
	}
	if len(ext.imageRequests()) != 1 {
		t.Fatalf("vision calls = %d, want 1", len(ext.imageRequests()))
	}
}

func TestVisionEnabledWithNonVisionExtractorSkips(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	imgID := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeee11"
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgID}},
	}
	backend := newVisionTestBackend(sessions, messages)
	backend.putImage(imgID, &wechat.DecodedImage{Data: []byte("image-data"), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	// The plain fakeExtractor does not implement ImageExtractor.
	ext := &fakeExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.VisionEnabled = true
	cfg.VisionMaxImagesPerSync = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 0 || ext.callCount() != 0 {
		t.Fatalf("sync result = %+v calls=%d", res, ext.callCount())
	}
	wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerA")
	if wm == nil || wm.LastSeq != 1 {
		t.Fatalf("watermark = %+v", wm)
	}
	// The image is still decrypted once before the extractor capability check.
	if reads := backend.reads(); len(reads) != 1 || reads[0] != imgID {
		t.Fatalf("image reads = %v", reads)
	}
}
