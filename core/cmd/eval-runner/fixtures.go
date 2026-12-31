package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"

	_ "image/jpeg"
	_ "image/png"

	"wx-todo-studio/core/internal/llm"
)

type fixtureServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	fixtures []CaseFixture
	counter  map[int]int
	// matchCounts records how many requests were dispatched to each fixture.
	matchCounts map[int]int
	// requests is the authoritative log of every parsed LLM request; fixture
	// count assertions are evaluated against this log so default fallback
	// responses or first-match shadowing can never hide an unexpected request.
	requests []fixtureRequest
}

func (f *fixtureServer) fixtureMatchCount(i int) int {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.matchCounts[i]
}

func fixtureRouteMatches(fx CaseFixture, req fixtureRequest) bool {
	kind := fx.Kind
	if kind == "" {
		kind = "chat"
	}
	if kind != req.Kind {
		return false
	}
	if fx.Match != "" && !strings.Contains(req.UserText, fx.Match) {
		return false
	}
	return true
}

// fixtureSelectorCount counts logged requests that match the fixture's
// routing selector (kind + Match). For shape-only fixtures without a routing
// Match selector, full constraint matching defines the target shape.
func (f *fixtureServer) fixtureSelectorCount(i int) int {
	if f == nil || i < 0 || i >= len(f.fixtures) {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fx := f.fixtures[i]
	count := 0
	for _, req := range f.requests {
		if fx.Match != "" {
			if fixtureRouteMatches(fx, req) {
				count++
			}
			continue
		}
		if hasStructuredFixtureConstraints(fx) || hasFixtureImageConstraints(fx) {
			if fixtureRouteMatches(fx, req) && fixtureRequirementsMet(fx, req) {
				count++
			}
			continue
		}
		if fixtureRouteMatches(fx, req) {
			count++
		}
	}
	return count
}

// fixtureRequirementMatchCount counts logged requests satisfying both route
// selector and all fixture constraints, regardless of response dispatch order.
func (f *fixtureServer) fixtureRequirementMatchCount(i int) int {
	if f == nil || i < 0 || i >= len(f.fixtures) {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fx := f.fixtures[i]
	count := 0
	for _, req := range f.requests {
		if fixtureRouteMatches(fx, req) && fixtureRequirementsMet(fx, req) {
			count++
		}
	}
	return count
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
	fs := &fixtureServer{fixtures: fixtures, counter: map[int]int{}, matchCounts: map[int]int{}}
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
	Kind             string
	UserText         string
	SystemTxt        string
	Markers          []fixtureMarker
	ImageURLs        []string
	Unpaired         int
	PayloadLen       int
	DigestLines      []int
	DigestLinesValid bool
}

// fixtureMarker is one paired "[附图 img_k — 对应消息 #N]" text part followed
// by its image_url part in the native multimodal wire format.
type fixtureMarker struct {
	Tag     string
	LineNum int
	URL     string
}

var imageAnchorMarkerRe = regexp.MustCompile(`^\[附图\s+(img_\d+)\s*—\s*对应消息\s+#(\d+)\]$`)

func parseFixtureUserContent(raw json.RawMessage) (text string, markers []fixtureMarker, imageURLs []string, unpaired int) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "", nil, nil, 0
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil, nil, 0
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, nil, 0
	}
	var textParts []string
	var pending *fixtureMarker
	flushUnpaired := func() {
		if pending != nil {
			markers = append(markers, *pending)
			pending = nil
			unpaired++
		}
	}
	for _, p := range parts {
		switch strings.ToLower(strings.TrimSpace(p.Type)) {
		case "text":
			if p.Text != "" {
				textParts = append(textParts, p.Text)
			}
			if m := imageAnchorMarkerRe.FindStringSubmatch(strings.TrimSpace(p.Text)); len(m) == 3 {
				flushUnpaired()
				num, _ := strconv.Atoi(m[2])
				pending = &fixtureMarker{Tag: m[1], LineNum: num}
			} else {
				flushUnpaired()
			}
		case "image_url":
			url := ""
			if p.ImageURL != nil {
				url = strings.TrimSpace(p.ImageURL.URL)
			}
			imageURLs = append(imageURLs, url)
			if pending != nil {
				pending.URL = url
				markers = append(markers, *pending)
				pending = nil
			} else {
				unpaired++
			}
		}
	}
	flushUnpaired()
	return strings.Join(textParts, "\n"), markers, imageURLs, unpaired
}

func extractTextPart(raw json.RawMessage) string {
	text, _, _, _ := parseFixtureUserContent(raw)
	return text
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
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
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
	parsed := fixtureRequest{PayloadLen: len(body)}
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			parsed.SystemTxt += extractTextPart(m.Content)
		case "user":
			userText, markers, urls, unpaired := parseFixtureUserContent(m.Content)
			parsed.UserText = userText
			parsed.Markers = markers
			parsed.ImageURLs = urls
			parsed.Unpaired = unpaired
		}
	}
	if strings.Contains(parsed.SystemTxt, "客观的微信截图描述助手") ||
		strings.Contains(parsed.UserText, "请只客观描述图片中的可见事实") {
		parsed.Kind = "image_summary"
	} else {
		parsed.Kind = "chat"
	}
	parsed.DigestLines, parsed.DigestLinesValid = extractDigestLineNumbers(parsed.UserText)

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
	f.requests = append(f.requests, req)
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
		if !fixtureRequirementsMet(fx, req) {
			continue
		}
		f.matchCounts[i]++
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

var digestLineNumberRe = regexp.MustCompile(`(?m)^#(\d+) `)

func extractDigestLineNumbers(user string) ([]int, bool) {
	matches := digestLineNumberRe.FindAllStringSubmatch(user, -1)
	nums := make([]int, 0, len(matches))
	for _, m := range matches {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return nums, false
		}
		nums = append(nums, n)
	}
	for i, n := range nums {
		if n != i+1 {
			return nums, false
		}
	}
	return nums, true
}

type parsedFeedbackPrompt struct {
	HeaderFound  bool
	ParseErr     bool
	Items        []map[string]any
	RawJSON      string
	GuardPresent bool
}

func parseFeedbackPrompt(req fixtureRequest) parsedFeedbackPrompt {
	out := parsedFeedbackPrompt{GuardPresent: strings.Contains(req.SystemTxt, llm.FeedbackGuardPrompt)}
	idx := strings.Index(req.UserText, llm.FeedbackPromptHeader)
	if idx < 0 {
		return out
	}
	out.HeaderFound = true
	start := idx + len(llm.FeedbackPromptHeader)
	rest := req.UserText[start:]
	end := strings.Index(rest, "\n\n")
	if end >= 0 {
		rest = rest[:end]
	}
	out.RawJSON = strings.TrimSpace(rest)
	if err := json.Unmarshal([]byte(out.RawJSON), &out.Items); err != nil {
		out.ParseErr = true
		out.Items = nil
	}
	return out
}

func hasFeedbackFixtureConstraints(fx CaseFixture) bool {
	return fx.RequireFeedbackCount != nil ||
		len(fx.RequireFeedbackTitles) > 0 || len(fx.ForbidFeedbackTitles) > 0 ||
		len(fx.RequireFeedbackFields) > 0 ||
		len(fx.RequireFeedbackContains) > 0 || len(fx.ForbidFeedbackContains) > 0
}

func hasStructuredFixtureConstraints(fx CaseFixture) bool {
	return len(fx.Require) > 0 ||
		len(fx.RequireSystem) > 0 || len(fx.ForbidSystem) > 0 ||
		len(fx.ForbidUser) > 0 || len(fx.Forbid) > 0 ||
		len(fx.RequireDigestLines) > 0 || hasFeedbackFixtureConstraints(fx)
}

func fixtureRequiresMatch(fx CaseFixture) bool {
	if fx.ExpectMatches != nil {
		return *fx.ExpectMatches > 0
	}
	return hasFixtureImageConstraints(fx) || hasStructuredFixtureConstraints(fx)
}

func intSlicesEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func fixtureRequirementsMet(fx CaseFixture, req fixtureRequest) bool {
	if !containsAll(req.UserText, fx.Require) {
		return false
	}
	if !containsNone(req.UserText, fx.ForbidUser) || !containsNone(req.UserText, fx.Forbid) {
		return false
	}
	if !containsNone(req.SystemTxt, fx.Forbid) {
		return false
	}
	if !containsAll(req.SystemTxt, fx.RequireSystem) || !containsNone(req.SystemTxt, fx.ForbidSystem) {
		return false
	}
	if !fixtureImageRequirementsMet(fx, req) {
		return false
	}
	if len(fx.RequireDigestLines) > 0 || hasFeedbackFixtureConstraints(fx) {
		if !req.DigestLinesValid {
			return false
		}
	}
	if len(fx.RequireDigestLines) > 0 && !intSlicesEqual(req.DigestLines, fx.RequireDigestLines) {
		return false
	}
	if !hasFeedbackFixtureConstraints(fx) {
		return true
	}
	fb := parseFeedbackPrompt(req)
	if fx.RequireFeedbackCount != nil {
		want := *fx.RequireFeedbackCount
		if want == 0 {
			if fb.HeaderFound || fb.GuardPresent || len(fb.Items) != 0 {
				return false
			}
		} else {
			if !fb.HeaderFound || fb.ParseErr || len(fb.Items) != want || !fb.GuardPresent {
				return false
			}
		}
	}
	if len(fx.RequireFeedbackTitles) > 0 || len(fx.ForbidFeedbackTitles) > 0 || len(fx.RequireFeedbackFields) > 0 {
		if !fb.HeaderFound || fb.ParseErr {
			return false
		}
	}
	if len(fx.RequireFeedbackTitles) > 0 {
		titles := make([]string, 0, len(fb.Items))
		for _, item := range fb.Items {
			if s, ok := item["task_title"].(string); ok {
				titles = append(titles, s)
			}
		}
		for _, want := range fx.RequireFeedbackTitles {
			found := false
			for _, got := range titles {
				if got == want {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	if len(fx.ForbidFeedbackTitles) > 0 {
		for _, item := range fb.Items {
			s, _ := item["task_title"].(string)
			for _, forbid := range fx.ForbidFeedbackTitles {
				if s == forbid {
					return false
				}
			}
		}
	}
	if len(fx.RequireFeedbackFields) > 0 {
		if len(fb.Items) == 0 {
			return false
		}
		for _, item := range fb.Items {
			for _, field := range fx.RequireFeedbackFields {
				if _, ok := item[field]; !ok {
					return false
				}
			}
		}
	}
	if len(fx.RequireFeedbackContains) > 0 && !containsAll(fb.RawJSON, fx.RequireFeedbackContains) {
		return false
	}
	if len(fx.ForbidFeedbackContains) > 0 && !containsNone(fb.RawJSON, fx.ForbidFeedbackContains) {
		return false
	}
	return true
}

func hasFixtureImageConstraints(fx CaseFixture) bool {
	return fx.RequireImageCount > 0 ||
		len(fx.RequireImageOrder) > 0 ||
		len(fx.RequireImageLines) > 0 ||
		fx.RequireDistinctImages ||
		fx.RequireDecodableImages
}

func fixtureImageRequirementsMet(fx CaseFixture, req fixtureRequest) bool {
	if fx.RequireImageCount > 0 {
		if len(req.ImageURLs) != fx.RequireImageCount || len(req.Markers) != fx.RequireImageCount || req.Unpaired != 0 {
			return false
		}
	}
	if len(fx.RequireImageOrder) > 0 {
		if len(req.Markers) != len(fx.RequireImageOrder) || req.Unpaired != 0 {
			return false
		}
		for i, tag := range fx.RequireImageOrder {
			if req.Markers[i].Tag != tag || req.Markers[i].URL == "" {
				return false
			}
		}
	}
	if len(fx.RequireImageLines) > 0 {
		if len(req.Markers) != len(fx.RequireImageLines) || req.Unpaired != 0 {
			return false
		}
		for i, line := range fx.RequireImageLines {
			if req.Markers[i].LineNum != line || req.Markers[i].URL == "" {
				return false
			}
		}
	}
	if fx.RequireDistinctImages {
		if len(req.ImageURLs) == 0 {
			return false
		}
		seen := make(map[string]struct{}, len(req.ImageURLs))
		for _, u := range req.ImageURLs {
			if u == "" {
				return false
			}
			if _, dup := seen[u]; dup {
				return false
			}
			seen[u] = struct{}{}
		}
	}
	if fx.RequireDecodableImages {
		if len(req.ImageURLs) == 0 {
			return false
		}
		for _, u := range req.ImageURLs {
			if !decodableDataURL(u) {
				return false
			}
		}
	}
	return true
}

func decodableDataURL(raw string) bool {
	u := strings.TrimSpace(raw)
	if !strings.HasPrefix(u, "data:image/") {
		return false
	}
	idx := strings.Index(u, ",")
	if idx < 0 || idx+1 >= len(u) {
		return false
	}
	header := strings.ToLower(u[:idx])
	if !strings.Contains(header, ";base64") {
		return false
	}
	data, err := base64.StdEncoding.DecodeString(u[idx+1:])
	if err != nil || len(data) == 0 {
		return false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return false
	}
	return format == "png" || format == "jpeg"
}
