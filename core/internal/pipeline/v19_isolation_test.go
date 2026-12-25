package pipeline

import (
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/wechat"
)

func TestV19FilterSessionsIgnoresSynthesizedDisplayName(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	orch, _ := newTestOrchestrator(t, newFakeBackend(nil, nil), &fakeExtractor{}, config.Default(), now, nil)
	// Noise display-name keyword matches only the synthesized projection.
	orch.noise = NewNoiseFilter(NoiseFilterConfig{IgnoredNameKeywords: []string{"成员甲"}})

	room := wechat.Session{
		Username:               "900001@chatroom",
		DisplayName:            "900001@chatroom",
		IsGroup:                true,
		SynthesizedDisplayName: "成员甲、成员乙、成员丙等",
		LastTimestamp:          500,
	}

	// ignore_sessions substring matching must stay on raw ID/display name.
	cfg := config.Default()
	cfg.IgnoreSessions = []string{"成员甲"}
	if out := orch.filterSessions([]wechat.Session{room}, cfg); len(out) != 1 || out[0].Username != room.Username {
		t.Fatalf("ignore_sessions used synthesized name: %+v", out)
	}
	// noise.IgnoreTalker must stay on raw display name.
	cfg = config.Default()
	if out := orch.filterSessions([]wechat.Session{room}, cfg); len(out) != 1 || out[0].Username != room.Username {
		t.Fatalf("noise filter used synthesized name: %+v", out)
	}
	// watch_sessions legacy exact display-name matching must not accept the
	// synthesized name.
	cfg = config.Default()
	cfg.WatchSessions = []string{"成员甲、成员乙、成员丙等"}
	if out := orch.filterSessions([]wechat.Session{room}, cfg); len(out) != 0 {
		t.Fatalf("watch_sessions matched synthesized name: %+v", out)
	}
	// Exact raw talker ID still works.
	cfg = config.Default()
	cfg.WatchSessions = []string{room.Username}
	if out := orch.filterSessions([]wechat.Session{room}, cfg); len(out) != 1 || out[0].Username != room.Username {
		t.Fatalf("watch_sessions raw talker failed: %+v", out)
	}
	// Raw ID ignore substring still drops the session.
	cfg = config.Default()
	cfg.IgnoreSessions = []string{"900001"}
	if out := orch.filterSessions([]wechat.Session{room}, cfg); len(out) != 0 {
		t.Fatalf("ignore_sessions raw ID failed: %+v", out)
	}
}
