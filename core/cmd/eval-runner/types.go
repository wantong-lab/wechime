package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// EvalCase is one completely anonymized golden fixture. It exercises the real
// pipeline.Orchestrator.RunSync against a synthetic WeChat backend and, in
// offline mode, deterministic fixture LLM responses.
type EvalCase struct {
	ID          string `json:"id"`
	Category    string `json:"category"`
	Description string `json:"description"`

	Now           string `json:"now"`
	Mode          string `json:"mode,omitempty"` // incremental (default) | rescan
	LookbackHours int    `json:"lookback_hours,omitempty"`
	MaxSessions   int    `json:"max_sessions,omitempty"`
	LLMBackend    string `json:"llm_backend,omitempty"` // optional offline override
	LLMRetries    *int   `json:"llm_retries,omitempty"`

	VisionEnabled            bool   `json:"vision_enabled,omitempty"`
	VisionModel              string `json:"vision_model,omitempty"`
	AttachmentExtractEnabled bool   `json:"attachment_extract_enabled,omitempty"`

	// Explicit cloud context-budget test configuration. Nil keeps the backend
	// default (unknown cloud windows stay 0 and skip feedback injection).
	MaxContextTokens    *int     `json:"max_context_tokens,omitempty"`
	MaxFeedbackExamples *int     `json:"max_feedback_examples,omitempty"`
	SelfAliases         []string `json:"self_aliases,omitempty"`
	MentionOnlySessions []string `json:"mention_only_sessions,omitempty"`

	Sessions       []CaseSession      `json:"sessions"`
	Messages       []CaseMessage      `json:"messages"`
	PreWatermark   []CaseMessage      `json:"pre_watermark,omitempty"`
	Watermarks     []CaseWatermark    `json:"watermarks,omitempty"`
	BrokenSessions []string           `json:"broken_sessions,omitempty"`
	SeedTasks      []CaseSeedTask     `json:"seed_tasks,omitempty"`
	SeedFeedback   []CaseSeedFeedback `json:"seed_feedback,omitempty"`

	AttachmentFiles []CaseAttachmentFile `json:"attachment_files,omitempty"`
	Fixtures        []CaseFixture        `json:"fixtures,omitempty"`

	Expected CaseExpected `json:"expected"`
}

type CaseSession struct {
	Talker        string `json:"talker"`
	DisplayName   string `json:"display_name"`
	IsGroup       bool   `json:"is_group,omitempty"`
	Hidden        bool   `json:"hidden,omitempty"`
	LastTimestamp string `json:"last_timestamp,omitempty"`
}

type CaseMessage struct {
	Talker          string          `json:"talker"`
	Seq             int64           `json:"seq"`
	Time            string          `json:"time"`
	Type            int             `json:"type,omitempty"`
	Content         string          `json:"content"`
	Sender          string          `json:"sender,omitempty"`
	SenderName      string          `json:"sender_name,omitempty"`
	IsSelf          bool            `json:"is_self,omitempty"`
	AtSelf          bool            `json:"at_self,omitempty"`
	AtAll           bool            `json:"at_all,omitempty"`
	AtAllText       bool            `json:"at_all_text,omitempty"`
	AtAllMeta       bool            `json:"at_all_meta,omitempty"`
	HasOtherMention bool            `json:"has_other_mention,omitempty"`
	AtOthers        string          `json:"at_others,omitempty"`
	AppMsgType      int             `json:"app_msg_type,omitempty"`
	AppMsgNoise     bool            `json:"app_msg_noise,omitempty"`
	ImageID         string          `json:"image_id,omitempty"`
	Quote           *CaseQuote      `json:"quote,omitempty"`
	Attachment      *CaseAttachment `json:"attachment,omitempty"`
}

type CaseQuote struct {
	ReferSender  string `json:"refer_sender,omitempty"`
	ReferContent string `json:"refer_content,omitempty"`
}

type CaseAttachment struct {
	FileName string `json:"file_name"`
	FileExt  string `json:"file_ext,omitempty"`
	FileSize int64  `json:"file_size,omitempty"`
}

type CaseWatermark struct {
	Talker string `json:"talker"`
	Seq    int64  `json:"seq"`
	Time   string `json:"time"`
}

type CaseSeedTask struct {
	Title            string `json:"title"`
	Detail           string `json:"detail,omitempty"`
	Deadline         string `json:"deadline,omitempty"`
	Priority         string `json:"priority,omitempty"`
	Status           string `json:"status,omitempty"`
	SourceAccount    string `json:"source_account,omitempty"`
	SourceTalker     string `json:"source_talker,omitempty"`
	SourceTalkerName string `json:"source_talker_name,omitempty"`
	SourceSeq        int64  `json:"source_seq,omitempty"`
	SourceTime       string `json:"source_time,omitempty"`
}

// CaseSeedFeedback seeds one persisted dismiss_feedback row for offline eval.
type CaseSeedFeedback struct {
	ID               string                `json:"id,omitempty"`
	SourceAccount    string                `json:"source_account,omitempty"`
	SourceTalker     string                `json:"source_talker"`
	SourceTalkerName string                `json:"source_talker_name,omitempty"`
	SourceSeq        int64                 `json:"source_seq,omitempty"`
	SourceTime       string                `json:"source_time,omitempty"`
	TaskTitle        string                `json:"task_title,omitempty"`
	Title            string                `json:"title,omitempty"`
	Reason           string                `json:"reason"`
	Scope            string                `json:"scope,omitempty"`
	ContextStatus    string                `json:"context_status,omitempty"`
	ContextJSON      string                `json:"context_json,omitempty"`
	Context          []CaseFeedbackMessage `json:"context,omitempty"`
	UpdatedAt        string                `json:"updated_at,omitempty"`
	ExpiresAt        string                `json:"expires_at,omitempty"`
	Revision         int                   `json:"revision,omitempty"`
}

// CaseFeedbackMessage is one stored anonymous-role context message.
type CaseFeedbackMessage struct {
	Role       string `json:"role,omitempty"`
	Sender     string `json:"sender,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	IsSelf     bool   `json:"is_self,omitempty"`
	IsAnchor   bool   `json:"is_anchor,omitempty"`
	Content    string `json:"content"`
	Seq        int64  `json:"seq,omitempty"`
	Time       string `json:"time,omitempty"`
	MsgType    int    `json:"msg_type,omitempty"`
	AppMsgType int    `json:"app_msg_type,omitempty"`
}

type CaseAttachmentFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type CaseFixture struct {
	Kind     string          `json:"kind,omitempty"` // chat (default) | image_summary
	Match    string          `json:"match,omitempty"`
	Require  []string        `json:"require,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`
	Sequence []FixtureReply  `json:"sequence,omitempty"`

	// Native multimodal wire-format assertions. When any is set, the fixture
	// only matches when attached images are paired with "[附图 img_k — 对应消息 #N]"
	// markers in exact order; runCase also fails the case if the fixture never
	// matched, so negative golden cases still verify image ordering.
	RequireImageCount      int      `json:"require_image_count,omitempty"`
	RequireImageOrder      []string `json:"require_image_order,omitempty"`
	RequireImageLines      []int    `json:"require_image_lines,omitempty"`
	RequireDistinctImages  bool     `json:"require_distinct_images,omitempty"`
	RequireDecodableImages bool     `json:"require_decodable_images,omitempty"`

	// Structured request / feedback assertions. A fixture carrying any of
	// these must match at least once unless ExpectMatches explicitly says 0.
	RequireSystem           []string `json:"require_system,omitempty"`
	ForbidSystem            []string `json:"forbid_system,omitempty"`
	ForbidUser              []string `json:"forbid_user,omitempty"`
	Forbid                  []string `json:"forbid,omitempty"`
	RequireFeedbackCount    *int     `json:"require_feedback_count,omitempty"`
	RequireFeedbackTitles   []string `json:"require_feedback_titles,omitempty"`
	ForbidFeedbackTitles    []string `json:"forbid_feedback_titles,omitempty"`
	RequireFeedbackFields   []string `json:"require_feedback_fields,omitempty"`
	RequireFeedbackContains []string `json:"require_feedback_contains,omitempty"`
	ForbidFeedbackContains  []string `json:"forbid_feedback_contains,omitempty"`
	RequireDigestLines      []int    `json:"require_digest_lines,omitempty"`
	ExpectMatches           *int     `json:"expect_matches,omitempty"`
}

type FixtureReply struct {
	Content      json.RawMessage `json:"content,omitempty"`
	Text         string          `json:"text,omitempty"`
	FinishReason string          `json:"finish_reason,omitempty"`
}

type CaseExpected struct {
	Tasks                []ExpectedTask             `json:"tasks,omitempty"`
	Updates              []ExpectedUpdate           `json:"updates,omitempty"`
	UnchangedSeeds       []int                      `json:"unchanged_seeds,omitempty"`
	SessionsScanned      *int                       `json:"sessions_scanned,omitempty"`
	SessionsDeferred     *int                       `json:"sessions_deferred,omitempty"`
	SessionsFailed       *int                       `json:"sessions_failed,omitempty"`
	WatermarksAdvanced   *int                       `json:"watermarks_advanced,omitempty"`
	SkippedVoiceMessages *int                       `json:"skipped_voice_messages,omitempty"`
	LLMCalls             *int                       `json:"llm_calls,omitempty"`
	WatermarksUnchanged  []string                   `json:"watermarks_unchanged,omitempty"`
	WatermarksFinal      []CaseWatermark            `json:"watermarks_final,omitempty"`
	SessionSyncStates    []ExpectedSessionSyncState `json:"session_sync_states,omitempty"`
	TotalTasks           *int                       `json:"total_tasks,omitempty"`
	NoNewTasks           bool                       `json:"no_new_tasks,omitempty"`
	ForbidAttribution    bool                       `json:"forbid_attribution,omitempty"`
}

// ExpectedSessionSyncState asserts final SQLite session_sync_state fields.
type ExpectedSessionSyncState struct {
	Talker              string `json:"talker"`
	PendingFloorTS      int64  `json:"pending_floor_ts"`
	LastStatus          string `json:"last_status"`
	LastErrorCode       string `json:"last_error_code,omitempty"`
	ConsecutiveFailures *int   `json:"consecutive_failures,omitempty"`
}

type ExpectedTask struct {
	TitleContains     []string `json:"title_contains,omitempty"`
	TitleNotContains  []string `json:"title_not_contains,omitempty"`
	DetailContains    []string `json:"detail_contains,omitempty"`
	DetailNotContains []string `json:"detail_not_contains,omitempty"`
	DeadlineDate      string   `json:"deadline_date,omitempty"`
	DeadlineTime      string   `json:"deadline_time,omitempty"`
	DeadlineTimeEmpty bool     `json:"deadline_time_empty,omitempty"`
	NoDeadline        bool     `json:"no_deadline,omitempty"`
	Priority          string   `json:"priority,omitempty"`
	SourceTalker      string   `json:"source_talker,omitempty"`
	SourceSeq         int64    `json:"source_seq,omitempty"`
	SourceTime        string   `json:"source_time,omitempty"`
}

type ExpectedUpdate struct {
	Seed              int      `json:"seed"`
	AppendContains    []string `json:"append_contains,omitempty"`
	AppendNotContains []string `json:"append_not_contains,omitempty"`
	DeadlineUnchanged bool     `json:"deadline_unchanged,omitempty"`
	DeadlineDate      string   `json:"deadline_date,omitempty"`
	DeadlineTime      string   `json:"deadline_time,omitempty"`
	DeadlineTimeEmpty bool     `json:"deadline_time_empty,omitempty"`
	Priority          string   `json:"priority,omitempty"`
	SourceSeq         int64    `json:"source_seq,omitempty"`
	SourceTime        string   `json:"source_time,omitempty"`
}

func loadCases(dir string) ([]EvalCase, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read cases dir: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
			continue
		}
		names = append(names, ent.Name())
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no JSON cases found in %s", dir)
	}
	seen := map[string]bool{}
	out := make([]EvalCase, 0, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil, fmt.Errorf("read case %s: %w", name, rerr)
		}
		var c EvalCase
		if jerr := json.Unmarshal(data, &c); jerr != nil {
			return nil, fmt.Errorf("parse case %s: %w", name, jerr)
		}
		c.ID = strings.TrimSpace(c.ID)
		c.Category = strings.TrimSpace(c.Category)
		if c.ID == "" || c.Category == "" {
			return nil, fmt.Errorf("case %s missing id/category", name)
		}
		if seen[c.ID] {
			return nil, fmt.Errorf("duplicate case id %q", c.ID)
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	return out, nil
}
