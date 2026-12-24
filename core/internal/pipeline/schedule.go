package pipeline

import (
	"sort"
	"strings"
	"time"

	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

type scheduleCandidate struct {
	sess          wechat.Session
	talker        string
	state         *store.SessionSyncState
	failed        bool
	eligibleRetry bool
	lastScanned   int64
	deferredSince int64
	lastTimestamp int64
}

// scheduleFairSessions selects at most maxSessions candidates for an
// incremental tick when watch_sessions is empty. Eligible failed sessions are
// capped at max(1, maxSessions/4) retry slots so broken sessions can never
// starve healthy ones; remaining slots go to healthy deferred sessions
// (oldest deferred_since first), then rotating active sessions (oldest
// last_scanned_at first, newest session activity as tie-break). Every
// unselected candidate is returned as a SessionDeferral (preserving the
// earliest pending first-sync floor for sessions without a watermark).
func scheduleFairSessions(
	candidates []wechat.Session,
	wmByTalker map[string]*store.Watermark,
	stateByTalker map[string]*store.SessionSyncState,
	maxSessions int,
	now time.Time,
	floorTS int64,
) ([]wechat.Session, []store.SessionDeferral) {
	if len(candidates) == 0 || maxSessions <= 0 || len(candidates) <= maxSessions {
		return candidates, nil
	}
	nowUnix := now.Unix()
	items := make([]scheduleCandidate, 0, len(candidates))
	for _, sess := range candidates {
		talker := strings.TrimSpace(sess.Username)
		st := stateByTalker[talker]
		it := scheduleCandidate{
			sess: sess, talker: talker, state: st,
			lastTimestamp: sess.LastTimestamp,
		}
		if st != nil {
			it.lastScanned = st.LastScannedAt
			it.deferredSince = st.DeferredSince
			it.failed = st.ConsecutiveFailures > 0 || st.LastStatus == store.SessionStatusFailed
			it.eligibleRetry = it.failed && (st.NextRetryAt <= nowUnix || st.NextRetryAt == 0)
		}
		items = append(items, it)
	}

	retryCap := maxSessions / 4
	if retryCap < 1 {
		retryCap = 1
	}
	selected := make(map[string]struct{}, maxSessions)
	selectedOrder := make([]scheduleCandidate, 0, maxSessions)
	selectItem := func(it scheduleCandidate) {
		if _, dup := selected[it.talker]; dup {
			return
		}
		selected[it.talker] = struct{}{}
		selectedOrder = append(selectedOrder, it)
	}
	selectedCount := 0

	// 1. Eligible failed sessions, capped retry slots.
	eligibleFailed := make([]scheduleCandidate, 0)
	for _, it := range items {
		if it.eligibleRetry {
			eligibleFailed = append(eligibleFailed, it)
		}
	}
	sort.SliceStable(eligibleFailed, func(i, j int) bool {
		a, b := eligibleFailed[i], eligibleFailed[j]
		if a.lastScanned != b.lastScanned {
			return a.lastScanned < b.lastScanned
		}
		if a.lastTimestamp != b.lastTimestamp {
			return a.lastTimestamp > b.lastTimestamp
		}
		return a.talker < b.talker
	})
	for _, it := range eligibleFailed {
		if selectedCount >= retryCap || selectedCount >= maxSessions {
			break
		}
		selectItem(it)
		selectedCount++
	}

	// 2. Healthy deferred sessions (earliest deferred_since first).
	healthyDeferred := make([]scheduleCandidate, 0)
	for _, it := range items {
		if it.failed {
			continue
		}
		if it.state != nil && it.state.LastStatus == store.SessionStatusDeferred {
			healthyDeferred = append(healthyDeferred, it)
		}
	}
	sort.SliceStable(healthyDeferred, func(i, j int) bool {
		a, b := healthyDeferred[i], healthyDeferred[j]
		ad, bd := a.deferredSince, b.deferredSince
		if ad <= 0 {
			ad = int64(^uint64(0) >> 1) // missing timestamp sorts last
		}
		if bd <= 0 {
			bd = int64(^uint64(0) >> 1)
		}
		if ad != bd {
			return ad < bd
		}
		if a.lastScanned != b.lastScanned {
			return a.lastScanned < b.lastScanned
		}
		if a.lastTimestamp != b.lastTimestamp {
			return a.lastTimestamp > b.lastTimestamp
		}
		return a.talker < b.talker
	})
	for _, it := range healthyDeferred {
		if selectedCount >= maxSessions {
			break
		}
		selectItem(it)
		selectedCount++
	}

	// 3. Remaining rotating healthy sessions.
	rotating := make([]scheduleCandidate, 0)
	for _, it := range items {
		if it.failed {
			continue
		}
		if _, ok := selected[it.talker]; ok {
			continue
		}
		rotating = append(rotating, it)
	}
	sort.SliceStable(rotating, func(i, j int) bool {
		a, b := rotating[i], rotating[j]
		if a.lastScanned != b.lastScanned {
			return a.lastScanned < b.lastScanned
		}
		if a.lastTimestamp != b.lastTimestamp {
			return a.lastTimestamp > b.lastTimestamp
		}
		return a.talker < b.talker
	})
	for _, it := range rotating {
		if selectedCount >= maxSessions {
			break
		}
		selectItem(it)
		selectedCount++
	}

	selectedSessions := make([]wechat.Session, 0, selectedCount)
	for _, it := range selectedOrder {
		selectedSessions = append(selectedSessions, it.sess)
	}
	deferrals := make([]store.SessionDeferral, 0, len(items)-selectedCount)
	for _, it := range items {
		if _, ok := selected[it.talker]; ok {
			continue
		}
		pendingFloor := int64(0)
		wm := wmByTalker[it.talker]
		if wm == nil || (wm.LastTS <= 0 && wm.LastSeq <= 0) {
			pendingFloor = floorTS
			if it.state != nil && it.state.PendingFloorTS > 0 &&
				(pendingFloor <= 0 || it.state.PendingFloorTS < pendingFloor) {
				pendingFloor = it.state.PendingFloorTS
			}
		}
		deferrals = append(deferrals, store.SessionDeferral{
			Talker:         it.talker,
			PendingFloorTS: pendingFloor,
		})
	}
	return selectedSessions, deferrals
}
