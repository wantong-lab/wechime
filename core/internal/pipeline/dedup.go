package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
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
}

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

// IsFuzzyDuplicate reports whether title matches any existing candidate within
// the same deadline window by normalized containment or Levenshtein similarity.
func IsFuzzyDuplicate(title, deadlineDate string, existing []DedupCandidate) bool {
	norm := NormalizeTitle(title)
	if norm == "" {
		return true
	}
	for _, c := range existing {
		if !SameDeadlineWindow(deadlineDate, c.DeadlineDate) {
			continue
		}
		oldNorm := NormalizeTitle(c.Title)
		if oldNorm == "" {
			continue
		}
		if norm == oldNorm {
			return true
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
