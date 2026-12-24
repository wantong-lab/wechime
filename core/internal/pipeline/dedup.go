package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
	"unicode"

	"wx-todo-studio/core/internal/llm"
)

// NormalizeTitle lowercases and strips whitespace, punctuation and symbols for
// normalized task comparison.
func NormalizeTitle(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// DedupHash computes a normalized active-task dedup hash scoped to account,
// chat (talker), normalized title and deadline day window.
func DedupHash(account, talker, title, deadlineDate string) string {
	h := sha256.New()
	h.Write([]byte(strings.TrimSpace(account)))
	h.Write([]byte{0x1f})
	h.Write([]byte(strings.TrimSpace(talker)))
	h.Write([]byte{0x1f})
	h.Write([]byte(NormalizeTitle(title)))
	h.Write([]byte{0x1f})
	h.Write([]byte(strings.TrimSpace(deadlineDate)))
	return hex.EncodeToString(h.Sum(nil))
}

// DedupCandidate is an existing task checked for fuzzy duplication.
type DedupCandidate struct {
	Title        string
	DeadlineDate string
	Status       string
	CompletedAt  int64
	UpdatedAt    int64
}

// completedDedupRetention is how long a completed task can still block a
// fresh recurring task from being created.
const completedDedupRetention = 7 * 24 * time.Hour

// SameDeadlineWindow reports whether two deadlines fall in the same window
// (same deadline day, including both undated).
func SameDeadlineWindow(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// Similarity returns a rune-based Levenshtein similarity ratio in [0,1].
func Similarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 && len(rb) == 0 {
		return 1
	}
	maxLen := len(ra)
	if len(rb) > maxLen {
		maxLen = len(rb)
	}
	if maxLen == 0 {
		return 1
	}
	return 1 - float64(levenshtein(ra, rb))/float64(maxLen)
}

func levenshtein(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := 0; j <= len(b); j++ {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := cur[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			cur[j] = m
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

const fuzzySimilarityThreshold = 0.68

// withinFuzzyThreshold reports whether Levenshtein similarity reaches
// fuzzySimilarityThreshold. It applies two lossless O(n) upper-bound prunes
// before computing the O(n*m) DP matrix:
//  1. length ratio: similarity <= minLen/maxLen
//  2. rune multiset overlap: every unmatched rune in the longer string needs
//     at least one edit, so similarity <= overlap/maxLen
func withinFuzzyThreshold(rn, ro []rune) bool {
	maxLen := len(rn)
	if len(ro) > maxLen {
		maxLen = len(ro)
	}
	if maxLen == 0 {
		return true
	}
	minLen := len(rn)
	if len(ro) < minLen {
		minLen = len(ro)
	}
	// Compare exactly against 17/25 (0.68) to avoid floating-point boundary drift.
	if minLen*100 < 68*maxLen {
		return false
	}
	counts := make(map[rune]int, len(rn))
	for _, r := range rn {
		counts[r]++
	}
	overlap := 0
	for _, r := range ro {
		if counts[r] > 0 {
			overlap++
			counts[r]--
		}
	}
	if overlap*100 < 68*maxLen {
		return false
	}
	return 1-float64(levenshtein(rn, ro))/float64(maxLen) >= fuzzySimilarityThreshold
}

var dedupIdentifierRe = regexp.MustCompile(`[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)*|[甲乙丙丁戊己庚辛壬癸零〇一二两三四五六七八九十]`)

// identifierTokens extracts alphanumeric identifier/project-tag tokens (and
// single heavenly-stem CJK tags) that distinguish otherwise similar titles.
func identifierTokens(title string) map[string]struct{} {
	matches := dedupIdentifierRe.FindAllString(title, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(matches))
	for _, m := range matches {
		out[strings.ToLower(m)] = struct{}{}
	}
	return out
}

func isIdentifyingToken(tok string) bool {
	if tok == "" {
		return false
	}
	if strings.ContainsAny(tok, "-_") || len([]rune(tok)) == 1 {
		return true
	}
	for _, r := range tok {
		if r >= '0' && r <= '9' {
			return true
		}
	}
	return false
}

// hasConflictingIdentifiers reports whether two titles carry distinct
// identifying tokens (A vs B project tags, different numbers, CVE IDs, ports).
func hasConflictingIdentifiers(a, b string) bool {
	ta, tb := identifierTokens(a), identifierTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	for tok := range ta {
		if _, ok := tb[tok]; ok {
			continue
		}
		if isIdentifyingToken(tok) {
			return true
		}
	}
	for tok := range tb {
		if _, ok := ta[tok]; ok {
			continue
		}
		if isIdentifyingToken(tok) {
			return true
		}
	}
	return false
}

func completedCandidateRetired(c DedupCandidate, now time.Time) bool {
	if !strings.EqualFold(strings.TrimSpace(c.Status), "done") {
		return false
	}
	ref := c.CompletedAt
	if ref <= 0 {
		ref = c.UpdatedAt
	}
	if ref <= 0 {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	return now.Sub(time.Unix(ref, 0)) > completedDedupRetention
}

// IsFuzzyDuplicate reports whether title matches any existing candidate within
// the same deadline window by normalized containment or Levenshtein similarity.
// It uses the current wall clock for completed-task retention.
func IsFuzzyDuplicate(title, deadlineDate string, existing []DedupCandidate) bool {
	return IsFuzzyDuplicateAt(title, deadlineDate, existing, time.Now())
}

// IsFuzzyDuplicateAt is IsFuzzyDuplicate evaluated at now: completed tasks
// older than 7 days never block fresh recurring tasks, and distinct
// alphanumeric identifiers / project tags are never fuzzy-merged.
func IsFuzzyDuplicateAt(title, deadlineDate string, existing []DedupCandidate, now time.Time) bool {
	norm := NormalizeTitle(title)
	if norm == "" {
		return true
	}
	for _, c := range existing {
		if !SameDeadlineWindow(deadlineDate, c.DeadlineDate) {
			continue
		}
		if completedCandidateRetired(c, now) {
			continue
		}
		oldNorm := NormalizeTitle(c.Title)
		if oldNorm == "" {
			continue
		}
		if norm == oldNorm {
			return true
		}
		if hasConflictingIdentifiers(title, c.Title) {
			continue
		}
		rn, ro := []rune(norm), []rune(oldNorm)
		if len(rn) >= 4 && len(ro) >= 4 {
			if strings.Contains(oldNorm, norm) || strings.Contains(norm, oldNorm) {
				return true
			}
			if withinFuzzyThreshold(rn, ro) {
				return true
			}
		}
	}
	return false
}

// SuggestionToCandidate converts an LLM suggestion into a dedup candidate.
func SuggestionToCandidate(s llm.TaskSuggestion, deadlineDate string) DedupCandidate {
	return DedupCandidate{Title: s.Title, DeadlineDate: deadlineDate}
}
