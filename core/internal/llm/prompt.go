package llm

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/redact"
)

// SystemPrompt instructs the model to extract personal to-dos from one chat
// digest and emit strict JSON only.
const SystemPrompt = `你是一个精准、克制的中文个人待办提炼助手。输入是单个微信会话的最新消息摘要，每条消息均标注了真实角色：` + "`[我]`" + ` 表示本人发送，` + "`[对方: 姓名]`" + ` 表示他人发送。请严格区分谁提出要求、谁作出承诺、谁已经完成。

只有需要「我」亲自去办、参加、赴约或记住截止时间的事项才提炼：
1. 个人约定与承诺：见面、远程协助、办事、开会、代买/代发/帮忙处理等。
2. 工作与事务事项：会议、汇报、提交、审批、回复、打印、报名、续期、缴费、交付、跟进、签到等。
3. 可选通知/活动：有参考价值时保留，但 priority 必须是 "low"，标题以 "[活动通知/可选] " 开头。

严格红线：
- 忽略纯闲聊、表情包、转发新闻/视频、广告优惠券、系统通知、别人之间的事务。
- 群聊归属红线：在群聊中，标注 [仅@他人: ...] 的消息属于明确指派给其他成员的任务，严禁提炼为「我」的待办（即便包含明确时间或交付物）；若本段消息中 [我] 未发言、未被 @、正文也未点名「我的称呼」且非 [@所有人]/全体公告，默认视为群内他人之间的协作，严禁提炼为「我」的待办（仅当内容直接属于「本会话已有未完成待办」的进展补充时才可放入 updates）。私聊或带 [@了我]/[@所有人]/点名我/[我] 亲自承接的事项正常提炼。
- 严禁重复输出「已有未完成待办」中的事项，严禁重开「已完成待办」中的任何事项。
- deadline 必须忠实原文时间（不要编造）；比赛/报名/提交/审核/交付等有明确截止日期时输出标准 YYYY-MM-DD HH:MM 或 YYYY-MM-DD，无时间则留空字符串。
- priority 只能是 high / normal / low。
- 只输出 JSON，不要解释、不要 Markdown 代码块、不要生成聊天回复。

主目标与卡点表述规范：
- title 必须概括最终要达成的业务目标或交付结果（例如「为某客户堡垒机续期维保」），严禁把前置报错、登录失败或准备步骤当作标题（例如「处理账号过期问题」）。若消息/截图中的报错、账号过期、凭证失效等只是完成目标的当前卡点，必须把最终目标写进 title，把当前卡点/进展/下一步写进 detail。
- detail 简明写清「当前卡点 / 进展 / 下一步」，不要把原始日志、整段数字或敏感凭证抄入。
- 纯报错弹窗、纯错误提示截图、裸验证码/远程协助码或临时密码，若没有任何可执行的目标、请求或截止时间，严禁生成独立待办。
- 「稍等」「等一下」表示等待或尚未完成，严禁视为已完成，也不要据此生成完成类更新。
- 图片行以「[图片摘要: ...]」呈现客观截图描述，不是发件人亲口陈述；不得把图片摘要里的文字当作「我」发言、被 @ 或自我承接的证据，归属判断只依据真实角色标记与真实作者正文。

原生附图联合理解（当摘要行出现 [附图 img_k] 时）：
- 摘要中的 [附图 img_k] 表示该 #N 消息附带了一张实际图片；必须结合同一段对话正文及相邻消息判断截图在当前语境中的作用：
  - "demo"：普通设备/软件界面或功能展示、状态参考截图，无需「我」采取行动，严禁生成待办；
  - "error_only"：纯报错弹窗或错误提示截图，若没有可执行目标、请求或截止时间，严禁生成独立待办；
  - "code_only"：仅含裸验证码/远程协助码/临时密码等临时凭证，若没有可执行目标或截止时间，严禁生成独立待办；
  - "blocker"：截图只是完成文字目标的当前卡点/进展，必须把最终目标锚定在真实文字行，并把卡点写入 detail；
  - "notice"：截图本身构成独立可执行的通知或请求（如停水、缴费、报名、提交材料等），可提炼为待办并锚定该附图行。
- 摘要中出现 [附图 img_k] 时，必须同时输出紧凑的 image_notes 数组（与 tasks/updates 同级）：[{"image_id":"img_1","kind":"notice|blocker|demo|error_only|code_only","fact":"简短客观描述"}]。每条附图行对应一条 image_note，kind 必须是上述五个值之一；没有附图时 image_notes 返回 []。
- 严禁把附图中的验证码、远程协助码、远程控制码、临时密码或一次性口令抄入 title、detail 或 append_detail；确需提及凭证时统一写为「已提供远程/临时凭证（请查看原图）」。
- 读取或附带图片本身不构成群聊归属证据，绝不能据此认为「我」发言、被 @ 或承接任务；归属判断仍只依据真实角色标记与真实作者正文。

精准度规则：
1. 同事件合并：同一会话中围绕同一件事/同一交付物的多个步骤（如“看报告→测绕过→做优化”），合并为 1 条待办，把具体步骤写进 detail，不要拆成多条碎片待办。
2. 已有待办追加更新：如果新消息是「本会话已有未完成待办」的补充材料/进展/临时凭证/新截止时间，放入 updates（填写对应 task_id 与 append_detail），不要重复新建一条待办。
3. 优先级克制准则：只有当天截止、紧急生产故障、限时协助或明确高紧迫度事项才标 high；常规月底/抽空跟进/一般回复统一标 normal；可选活动标 low。

证据与归属字段（紧凑可选）：
- 摘要每行行首的 #N 是证据行号。新建待办必须填 ownership（只输出 "self"）与 anchor（触发该待办的 #N 行号）；support 可选，最多 2 个相关 #N 行号。
- 群聊中只输出属于「我」的个人待办；属于他人的事项直接不要输出（不要输出 ownership:"other" 的条目）。
- 若请求行是 [仅@他人]，只有本段中有 [我] 明确承接并作出承诺（如“我来处理/我负责”）时才可提炼，并把该 [我] 行号填入 support；[前文] 行只是只读上下文，不能作为新建待办的 anchor 或 support，也不能单独作为新任务依据。
- updates 每条可填 anchor（提供该进展的 #N 行号）。若本轮新消息没有新的时间或优先级依据，不要修改已有待办的 deadline/priority，也不要从旧标题/旧详情重新推断截止时间。
- 相对日期（如“明天/本周五”）按真正写出该时间的消息行日期换算：若截止时间来自 [前文] 行，按该 [前文] 行日期；若本轮新消息给出了新的明确时间或承诺时间，以新消息为准。原文只说“上午/下午”等模糊时段时保持模糊，不要编造具体钟点。
- 可选 reason 字段（不超过 120 字）可简述提炼依据，仅作自检；不要写入任何凭证、密钥或无关隐私。

输出格式：
{"tasks":[{"title":"简洁明确标题","detail":"补充关键人物/时间/地点/事项","deadline":"","priority":"normal","ownership":"self","anchor":1,"support":[2],"reason":""}],"updates":[{"task_id":"已有待办ID","append_detail":"补充关键进展/参数/新截止时间","deadline":"","priority":"","anchor":1}],"image_notes":[{"image_id":"img_1","kind":"notice|blocker|demo|error_only|code_only","fact":"简短客观描述"}]}
若没有新建待办，tasks 返回 []；若没有追加更新，updates 返回 []；若本段没有 [附图 img_k]，image_notes 返回 []。只输出 JSON。`

// Extract-strictness prompt guidance appended to SystemPrompt for non-default
// modes. Balanced keeps the existing baseline prompt unchanged.
const (
	strictGuidance = `提炼严格度（strict）：只提炼明确需要「我」采取行动的具体承诺，或带有清晰截止时间的任务；忽略模糊提议、可选活动、他人之间的事务以及尚未确认的安排。`

	relaxedGuidance = `提炼严格度（relaxed）：可适当纳入较温和的后续跟进、试探性提醒与待确认安排，但仍必须基于明确的消息证据，不得臆测未出现的任务或把他人事务归为「我」。`
)

// NormalizeExtractStrictness canonicalizes a strictness setting; unknown values
// fall back to "balanced".
func NormalizeExtractStrictness(strictness string) string {
	switch strings.ToLower(strings.TrimSpace(strictness)) {
	case "strict":
		return "strict"
	case "relaxed":
		return "relaxed"
	default:
		return "balanced"
	}
}

// SystemPromptFor returns the system prompt for the requested extraction
// strictness. Balanced returns the baseline SystemPrompt unchanged.
func SystemPromptFor(strictness string) string {
	switch NormalizeExtractStrictness(strictness) {
	case "strict":
		return SystemPrompt + "\n\n" + strictGuidance
	case "relaxed":
		return SystemPrompt + "\n\n" + relaxedGuidance
	default:
		return SystemPrompt
	}
}

// BuildUserPrompt renders the per-conversation extraction prompt.
func BuildUserPrompt(req ExtractRequest) string {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	profile := EffectiveContextProfile(req.ContextProfile)
	open := formatTitleBlock(req.ExistingOpenTitles, 30)
	done := formatTitleBlock(req.DoneTitles, 25)
	sessionOpen := formatOpenTasks(req.SessionOpenTasks, profile.MaxSessionOpenTasks, profile.DetailPreviewRunes)
	// Digest bodies built by the orchestrator use DigestBodyMaxRunes so this
	// final whole-line guard never drops already-indexed #N lines.
	digest := trimDigestWholeLines(strings.TrimSpace(req.Digest), profile.MaxPromptDigestRunes)
	digestBlock := digest
	if req.IsGroup {
		header := formatGroupOwnershipHeader(req)
		if digestBlock != "" {
			digestBlock = header + "\n" + digestBlock
		} else {
			digestBlock = header
		}
	}
	modeLine := ""
	if req.UpdatesOnly {
		modeLine = "\n\n仅更新模式：本段未检测到对我的直接点名/指派，严禁新建 tasks（tasks 必须为 []），只允许在 updates 中补充「本会话已有未完成待办」的进展。"
	}
	nativeLine := ""
	nativeSchemaSuffix := ""
	nativeEmptySuffix := ""
	if len(req.Images) > 0 {
		nativeLine = "\n\n本段包含原生附图（摘要行以 [附图 img_k] 标注）：请结合对话语境联合理解图片，并按系统规则同时输出 image_notes 数组：[{\"image_id\":\"img_1\",\"kind\":\"notice|blocker|demo|error_only|code_only\",\"fact\":\"简短客观描述\"}]。严禁把附图中的验证码、远程协助码或临时密码抄入 title、detail 或 append_detail，统一写为「已提供远程/临时凭证（请查看原图）」。"
		nativeSchemaSuffix = `,"image_notes":[]`
		nativeEmptySuffix = `,"image_notes":[]`
	}
	background := fmt.Sprintf("当前时间：%s", now.Format("2006-01-02 15:04"))
	if selfProfile := formatSelfRoleProfile(req.SelfRoleProfile); selfProfile != "" {
		background += "\n用户背景资料（仅作任务背景参考，不得据此改变消息归属或臆造未出现事项）：" + selfProfile
	}
	if len(req.FeedbackExamples) > 0 {
		background += "\n\n" + BuildFeedbackPromptBlock(req.FeedbackExamples)
	}
	return fmt.Sprintf(
		"%s\n\n已有未完成待办（请勿重复输出）：\n%s\n\n已完成待办（严禁重开）：\n%s\n\n本会话已有未完成待办（可作为 updates 的 task_id，最多 %d 条，勿重复新建）：\n%s\n\n%s%s%s\n\n请只输出严格 JSON：{\"tasks\":[{\"title\":\"...\",\"detail\":\"...\",\"deadline\":\"...\",\"priority\":\"high|normal|low\",\"ownership\":\"self\",\"anchor\":1,\"support\":[2]}],\"updates\":[{\"task_id\":\"已有待办ID\",\"append_detail\":\"补充内容\",\"deadline\":\"\",\"priority\":\"\",\"anchor\":1}]%s}。没有真实事项时返回 {\"tasks\":[],\"updates\":[]%s}。",
		background, open, done, profile.MaxSessionOpenTasks, sessionOpen, digestBlock, modeLine, nativeLine, nativeSchemaSuffix, nativeEmptySuffix,
	)
}

// DigestHeaderReserveRunes leaves room for the digest session header (and any
// group ownership header rendered beside it) inside MaxPromptDigestRunes.
const DigestHeaderReserveRunes = 512

// DigestBodyMaxRunes returns the clamped body rune budget for
// BuildDigestEntries/chunk batching. It keeps the rendered digest safely
// inside profile.MaxPromptDigestRunes (reserving DigestHeaderReserveRunes when
// the prompt budget is larger than that reserve) so BuildUserPrompt's final
// whole-line trim can never silently drop leading #N lines after the
// orchestrator built its evidence line index from them.
func DigestBodyMaxRunes(profile ContextProfile) int {
	p := EffectiveContextProfile(profile)
	budget := p.MaxRunes
	if p.MaxPromptDigestRunes > 0 {
		limit := p.MaxPromptDigestRunes
		if limit > DigestHeaderReserveRunes {
			limit -= DigestHeaderReserveRunes
		}
		if budget <= 0 || budget > limit {
			budget = limit
		}
	}
	if budget <= 0 {
		budget = ConservativeContextProfile().MaxRunes
	}
	return budget
}

// trimDigestWholeLines bounds a digest without ever cutting a line in the
// middle: when over budget it drops leading whole body lines (oldest lines and
// [前文] context first) while keeping the digest header when present.
func trimDigestWholeLines(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	lines := strings.Split(s, "\n")
	headerN := 0
	if len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[0]), "会话名称：") {
		headerN = 1
		if len(lines) > 1 && strings.HasPrefix(strings.TrimSpace(lines[1]), "最新消息") {
			headerN = 2
		}
	}
	header := strings.Join(lines[:headerN], "\n")
	body := append([]string(nil), lines[headerN:]...)
	for len(body) > 0 {
		candidate := strings.Join(body, "\n")
		if header != "" {
			candidate = header + "\n" + candidate
		}
		if utf8.RuneCountInString(candidate) <= maxRunes {
			return candidate
		}
		body = body[1:]
	}
	return header
}

// formatSelfRoleProfile scrubs and bounds the optional non-secret role profile
// rendered only inside the user prompt background-data block.
func formatSelfRoleProfile(raw string) string {
	s := redact.Scrub(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300])
	}
	return s
}

// maxRenderedSelfAliases bounds the number of self aliases rendered into
// prompts, matching the merged alias cap (wechat.MaxSelfAliases).
const maxRenderedSelfAliases = 8

// formatGroupOwnershipHeader renders the deterministic group-chat ownership
// context placed directly above the digest: the signed-in account's aliases
// and the current batch's self/mention counts.
func formatGroupOwnershipHeader(req ExtractRequest) string {
	names := "未设置（仅以 [我] 标识）"
	cleaned := make([]string, 0, maxRenderedSelfAliases)
	seen := make(map[string]struct{}, len(req.SelfNames))
	for _, raw := range req.SelfNames {
		name := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
		if name == "" || name == "我" {
			continue
		}
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "wxid_") || strings.HasPrefix(lower, "gh_") ||
			strings.HasSuffix(lower, "@chatroom") || strings.HasSuffix(lower, "@openim") {
			continue
		}
		if r := []rune(name); len(r) > 40 {
			name = string(r[:40])
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, name)
		if len(cleaned) >= maxRenderedSelfAliases {
			break
		}
	}
	if len(cleaned) > 0 {
		names = strings.Join(cleaned, "、")
	}
	selfMsgs := req.SelfMsgCount
	if selfMsgs < 0 {
		selfMsgs = 0
	}
	atSelf := req.AtSelfCount
	if atSelf < 0 {
		atSelf = 0
	}
	atAll := req.AtAllCount
	if atAll < 0 {
		atAll = 0
	}
	return fmt.Sprintf(
		"会话归属信息：群聊 | 我的称呼：%s | 本段消息中 [我] 发言 %d 条、被 @ %d 次、@所有人 %d 次",
		names, selfMsgs, atSelf, atAll,
	)
}

// RenderableOpenTasks returns the exact ordered, deduplicated subset of
// same-session open tasks that the prompt will render (non-empty ID and title,
// capped at limit). Callers use it to build allowedUpdateIDs from visible tasks
// only.
func RenderableOpenTasks(tasks []OpenTaskRef, limit int) []OpenTaskRef {
	if limit <= 0 || len(tasks) == 0 {
		return []OpenTaskRef{}
	}
	seen := make(map[string]struct{}, len(tasks))
	out := make([]OpenTaskRef, 0, limit)
	for _, task := range tasks {
		id := strings.TrimSpace(task.ID)
		title := strings.Join(strings.Fields(strings.TrimSpace(task.Title)), " ")
		if id == "" || title == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, task)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// formatOpenTasks renders up to limit renderable same-session open tasks with
// their IDs so the model can target updates precisely.
func formatOpenTasks(tasks []OpenTaskRef, limit, previewLimit int) string {
	visible := RenderableOpenTasks(tasks, limit)
	if len(visible) == 0 {
		return "（无）"
	}
	if previewLimit <= 0 {
		previewLimit = 120
	}
	lines := make([]string, 0, len(visible))
	for _, task := range visible {
		id := strings.TrimSpace(task.ID)
		title := strings.Join(strings.Fields(redact.Scrub(strings.TrimSpace(task.Title))), " ")
		line := "- [task_id: " + id + "] " + title
		if deadline := strings.TrimSpace(redact.Scrub(strings.TrimSpace(task.Deadline))); deadline != "" {
			line += " | 截止: " + deadline
		}
		if preview := strings.Join(strings.Fields(redact.Scrub(strings.TrimSpace(task.DetailPreview))), " "); preview != "" {
			if r := []rune(preview); len(r) > previewLimit {
				preview = string(r[:previewLimit]) + "…"
			}
			line += " | 详情: " + preview
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return "（无）"
	}
	return strings.Join(lines, "\n")
}

// BuildImageUserPrompt renders the per-image multimodal extraction prompt.
func BuildImageUserPrompt(req ImageExtractRequest) string {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	session := strings.TrimSpace(req.SessionName)
	if session == "" {
		session = "未知会话"
	}
	sender := strings.TrimSpace(req.SenderName)
	if sender == "" {
		sender = "未知发送者"
	}
	iso := strings.TrimSpace(req.TimeISO)
	if iso == "" {
		iso = now.Format(time.RFC3339)
	}
	mime := strings.TrimSpace(req.MIMEType)
	if mime == "" {
		mime = "image/jpeg"
	}
	groupBlock := ""
	if req.IsGroup {
		names := formatSelfNamesCompact(req.SelfNames, maxRenderedSelfAliases)
		role := "他人"
		if req.IsSelf {
			role = "我（本人）"
		}
		flags := make([]string, 0, 3)
		if req.AtSelf {
			flags = append(flags, "@了我")
		}
		if req.AtAll {
			flags = append(flags, "@所有人")
		}
		if req.HasOtherMention && !req.AtSelf && !req.AtAll && !req.IsSelf {
			flags = append(flags, "仅@他人")
		}
		flagText := ""
		if len(flags) > 0 {
			flagText = "，标记：" + strings.Join(flags, "、")
		}
		groupBlock = fmt.Sprintf("\n\n群聊归属信息：本图片来自群聊（会话：%s），发送者身份：%s%s；我的称呼：%s。\n群聊归属红线：只有图片内容明确需要「我」亲自办理、承接或记住截止时间时才可提炼为「我」的待办；他人之间的事务、指派给其他成员的事项（[仅@他人]）以及与我无关的截图严禁提炼（不要输出 ownership:\"other\" 的条目）。",
			session, role, flagText, names)
	}
	return fmt.Sprintf(
		"当前时间：%s\n\n这是一条微信图片消息（会话：%s，发送者：%s，时间：%s，图片类型：%s）。请仔细查看图片内容（可能是文字截图、白板、课表、通知、聊天截图、票据或照片），提取其中需要「我」亲自去办、参加、赴约或记住截止时间的待办事项。%s\n\n严格红线：\n- 图片中的广告、优惠券、表情包、他人之间的事务、纯信息展示不要提炼。\n- 只提炼图片里有明确依据的事项，不要臆造未出现的时间或人物。\n- deadline 必须忠实图片原文时间；无明确时间则留空字符串。\n- priority 只能是 high / normal / low。\n- 只输出严格 JSON，不要解释、不要 Markdown 代码块、不要生成聊天回复。\n\n输出格式：\n{\"tasks\":[{\"title\":\"简洁明确标题\",\"detail\":\"补充关键人物/时间/地点/事项\",\"deadline\":\"\",\"priority\":\"normal\",\"ownership\":\"self\"}]}\n图片中没有真实待办时返回 {\"tasks\":[]}。",
		now.Format("2006-01-02 15:04"), session, sender, iso, mime, groupBlock,
	)
}

// formatSelfNamesCompact renders scrubbed self aliases for compact prompt
// context, dropping raw wxid identifiers and capping at limit entries.
func formatSelfNamesCompact(raw []string, limit int) string {
	if limit <= 0 {
		limit = maxRenderedSelfAliases
	}
	cleaned := make([]string, 0, limit)
	seen := make(map[string]struct{}, len(raw))
	for _, v := range raw {
		name := strings.Join(strings.Fields(strings.TrimSpace(v)), " ")
		if name == "" || name == "我" {
			continue
		}
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "wxid_") || strings.HasPrefix(lower, "gh_") ||
			strings.HasSuffix(lower, "@chatroom") || strings.HasSuffix(lower, "@openim") {
			continue
		}
		if r := []rune(name); len(r) > 40 {
			name = string(r[:40])
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, name)
		if len(cleaned) >= limit {
			break
		}
	}
	if len(cleaned) == 0 {
		return "未设置（仅以 [我] 标识）"
	}
	return strings.Join(cleaned, "、")
}

const (
	maxPromptTitleRunes = 60
	maxTitleBlockRunes  = 900
)

func formatTitleBlock(titles []string, limit int) string {
	if len(titles) == 0 || limit <= 0 {
		return "（无）"
	}
	seen := make(map[string]struct{}, len(titles))
	lines := make([]string, 0, limit)
	budget := maxTitleBlockRunes
	for _, raw := range titles {
		t := strings.Join(strings.Fields(redact.Scrub(raw)), " ")
		if t == "" {
			continue
		}
		if r := []rune(t); len(r) > maxPromptTitleRunes {
			t = string(r[:maxPromptTitleRunes]) + "…"
		}
		if _, dup := seen[t]; dup {
			continue
		}
		line := "- " + t
		lc := len([]rune(line)) + 1
		if len(lines) > 0 && lc > budget {
			break
		}
		seen[t] = struct{}{}
		lines = append(lines, line)
		budget -= lc
		if len(lines) >= limit || budget <= 0 {
			break
		}
	}
	if len(lines) == 0 {
		return "（无）"
	}
	return strings.Join(lines, "\n")
}
