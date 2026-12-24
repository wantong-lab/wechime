package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

type fixtureServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	fixtures []CaseFixture
	counter  map[int]int
}

func prepareFixtures(fixtures []CaseFixture, seedIDs []string) []CaseFixture {
	tokens := make([]string, len(seedIDs))
	for i := range seedIDs {
		tokens[i] = "__SEED_" + strconv.Itoa(i) + "__"
	}
	repl := func(raw []byte) json.RawMessage {
		if len(raw) == 0 {
			return nil
		}
		s := string(raw)
		for i, tok := range tokens {
			s = strings.ReplaceAll(s, tok, seedIDs[i])
		}
		return json.RawMessage(s)
	}
	out := make([]CaseFixture, len(fixtures))
	for i, f := range fixtures {
		cp := f
		cp.Response = repl(f.Response)
		if len(f.Sequence) > 0 {
			cp.Sequence = make([]FixtureReply, len(f.Sequence))
			for j, r := range f.Sequence {
				text := r.Text
				for k, tok := range tokens {
					text = strings.ReplaceAll(text, tok, seedIDs[k])
				}
				cp.Sequence[j] = FixtureReply{
					Content: repl(r.Content), Text: text, FinishReason: r.FinishReason,
				}
			}
		}
		out[i] = cp
	}
	return out
}

func newFixtureServer(fixtures []CaseFixture) *fixtureServer {
	fs := &fixtureServer{fixtures: fixtures, counter: map[int]int{}}
	fs.server = httptest.NewServer(http.HandlerFunc(fs.handle))
	return fs
}

func (f *fixtureServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *fixtureServer) URL() string {
	if f == nil || f.server == nil {
		return ""
	}
	return f.server.URL
}

type fixtureRequest struct {
	Kind      string
	UserText  string
	SystemTxt string
}

func extractTextPart(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

func (f *fixtureServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/models", "/api/tags":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	case "/v1/chat/completions", "/api/chat":
	default:
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	parsed := fixtureRequest{}
	for _, m := range req.Messages {
		text := extractTextPart(m.Content)
		switch m.Role {
		case "system":
			parsed.SystemTxt += text
		case "user":
			parsed.UserText = text
		}
	}
	if strings.Contains(parsed.SystemTxt, "客观的微信截图描述助手") ||
		strings.Contains(parsed.UserText, "请只客观描述图片中的可见事实") {
		parsed.Kind = "image_summary"
	} else {
		parsed.Kind = "chat"
	}

	content, finishReason := f.reply(parsed)
	if r.URL.Path == "/api/chat" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message":     map[string]any{"content": content},
			"done_reason": finishReason,
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{
			"finish_reason": finishReason,
			"message":       map[string]any{"content": content},
		}},
	})
}

func (f *fixtureServer) reply(req fixtureRequest) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.fixtures {
		fx := f.fixtures[i]
		kind := fx.Kind
		if kind == "" {
			kind = "chat"
		}
		if kind != req.Kind {
			continue
		}
		if fx.Match != "" && !strings.Contains(req.UserText, fx.Match) {
			continue
		}
		ok := true
		for _, must := range fx.Require {
			if !strings.Contains(req.UserText, must) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		idx := f.counter[i]
		f.counter[i] = idx + 1
		if len(fx.Sequence) > 0 {
			pos := idx
			if pos >= len(fx.Sequence) {
				pos = len(fx.Sequence) - 1
			}
			rep := fx.Sequence[pos]
			reason := rep.FinishReason
			if reason == "" {
				reason = "stop"
			}
			content := ""
			if rep.Text != "" {
				content = rep.Text
			} else if len(rep.Content) > 0 {
				content = strings.TrimSpace(string(rep.Content))
			} else {
				content = defaultFixtureContent(req.Kind)
			}
			return content, reason
		}
		if len(fx.Response) > 0 {
			return strings.TrimSpace(string(fx.Response)), "stop"
		}
		return defaultFixtureContent(req.Kind), "stop"
	}
	return defaultFixtureContent(req.Kind), "stop"
}

func defaultFixtureContent(kind string) string {
	if kind == "image_summary" {
		return `{"summary":""}`
	}
	return `{"tasks":[],"updates":[]}`
}
