import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
} from 'react';
import { parseCoreError } from '../../api/client';
import type { DismissFeedbackItem, DismissFeedbackRecapturePreview } from '../../api/types';
import { useTopLayerEscape } from '../../motion';
import { resolveFeedbackAccount, useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';
import { epochSecondsToMs, clampCodePoints, contextRoleLabel, contextStatusLabel, countCodePoints, isZeroAnchor, DISMISS_REASON_MAX } from '../../utils/feedback';
import { formatDateTime } from '../../utils/format';

type ManagerView = 'list' | 'detail' | 'edit';

interface RecaptureState {
  id: string;
  revision: number;
  accountKey: string;
  accountGen: number;
  preview: DismissFeedbackRecapturePreview | null;
  loading: boolean;
  legacyChecked: boolean;
  error: string | null;
}

function feedbackDate(seconds: number): string {
  const ms = epochSecondsToMs(seconds);
  return ms ? formatDateTime(ms) : '—';
}

function canRecapture(item: DismissFeedbackItem): boolean {
  return !isZeroAnchor(item) && (item.contextStatus !== 'captured' || item.messages.length === 0);
}

/** Independent top-level feedback management dialog (mounted at MainWindow root). */
export function FeedbackManagerModal() {
  const items = useAppStore((state) => state.feedbackItems);
  const total = useAppStore((state) => state.feedbackTotal);
  const talks = useAppStore((state) => state.feedbackTalks);
  const loading = useAppStore((state) => state.feedbackLoading);
  const listError = useAppStore((state) => state.feedbackError);
  const query = useAppStore((state) => state.feedbackQuery);
  const talker = useAppStore((state) => state.feedbackTalker);
  const offset = useAppStore((state) => state.feedbackOffset);
  const limit = useAppStore((state) => state.feedbackLimit);
  const detailId = useAppStore((state) => state.feedbackDetailId);
  const detail = useAppStore((state) => state.feedbackDetail);
  const detailLoading = useAppStore((state) => state.feedbackDetailLoading);
  const detailError = useAppStore((state) => state.feedbackDetailError);
  const accountKey = useAppStore((state) => resolveFeedbackAccount(state));
  const accountGen = useAppStore((state) => state.feedbackAccountGen);

  const closeFeedbackManager = useAppStore((state) => state.closeFeedbackManager);
  const refreshFeedbackList = useAppStore((state) => state.refreshFeedbackList);
  const openFeedbackDetail = useAppStore((state) => state.openFeedbackDetail);
  const closeFeedbackDetail = useAppStore((state) => state.closeFeedbackDetail);
  const updateDismissFeedback = useAppStore((state) => state.updateDismissFeedback);
  const deleteDismissFeedback = useAppStore((state) => state.deleteDismissFeedback);
  const getDismissFeedbackRecapturePreview = useAppStore((state) => state.getDismissFeedbackRecapturePreview);
  const recaptureDismissFeedback = useAppStore((state) => state.recaptureDismissFeedback);

  const [view, setView] = useState<ManagerView>('list');
  const [activeId, setActiveId] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [deleteBusyId, setDeleteBusyId] = useState<string | null>(null);
  const [editDraft, setEditDraft] = useState('');
  const [editBaseRevision, setEditBaseRevision] = useState(1);
  const [editConflict, setEditConflict] = useState(false);
  const [editDeleted, setEditDeleted] = useState(false);
  const [editError, setEditError] = useState<string | null>(null);
  const [savingEdit, setSavingEdit] = useState(false);
  const [recapture, setRecapture] = useState<RecaptureState | null>(null);
  const editLatestRevisionRef = useRef(1);
  const editTokenRef = useRef(0);
  const recaptureSeqRef = useRef(0);
  const saveSeqRef = useRef(0);
  const deleteSeqRef = useRef(0);
  const liveAccountKey = (): string => resolveFeedbackAccount(useAppStore.getState());
  const liveAccountGen = (): number => useAppStore.getState().feedbackAccountGen;
  const rootRef = useRef<HTMLDivElement | null>(null);
  const searchRef = useRef<HTMLInputElement | null>(null);
  const returnFocusRef = useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement ? document.activeElement : null,
  );
  const composingRef = useRef(false);

  const restoreFocus = (): void => {
    const previous = returnFocusRef.current;
    returnFocusRef.current = null;
    if (!previous || !previous.isConnected || typeof previous.focus !== 'function') return;
    try {
      previous.focus();
    } catch {
      // ignore
    }
  };

  useEffect(() => {
    try {
      searchRef.current?.focus();
    } catch {
      // ignore
    }
    return () => {
      restoreFocus();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // Detail auto-return only applies outside the editor; deleting while editing
  // keeps the local draft and surfaces the deletion state instead.
  useEffect(() => {
    if (view === 'list') return;
    if (view === 'edit') {
      if (!detailId && !detailLoading && !editDeleted) {
        // Explicit edit invalidation token: reconnect 404 marks the record
        // deleted and invalidates every in-flight save response without
        // discarding the local draft or surfacing a second error prompt.
        editTokenRef.current += 1;
        saveSeqRef.current += 1;
        setSavingEdit(false);
        setEditDeleted(true);
        setEditError(null);
      }
      return;
    }
    if (!detailId && !detailLoading) {
      if (detailError) setActionError(detailError);
      setView('list');
      setActiveId(null);
      setRecapture(null);
    }
  }, [view, detailId, detailLoading, editDeleted, detailError]);

  // Track external updates while editing: preserve the draft and surface conflict.
  useEffect(() => {
    if (view !== 'edit' || !detail || !activeId || detail.id !== activeId) return;
    editLatestRevisionRef.current = detail.revision;
    if (detail.revision !== editBaseRevision) {
      setEditConflict(true);
    }
  }, [view, detail, activeId, editBaseRevision]);

  // Account generation changes (including A -> empty -> A) invalidate local
  // editor/recapture caches immediately and clear the saving lock.
  const previousAccountGenRef = useRef(accountGen);
  useEffect(() => {
    if (previousAccountGenRef.current === accountGen) return;
    previousAccountGenRef.current = accountGen;
    recaptureSeqRef.current += 1;
    saveSeqRef.current += 1;
    deleteSeqRef.current += 1;
    editTokenRef.current += 1;
    editLatestRevisionRef.current = 1;
    setView('list');
    setActiveId(null);
    setActionError(null);
    setDeleteBusyId(null);
    setSavingEdit(false);
    setEditDraft('');
    setEditBaseRevision(1);
    setEditConflict(false);
    setEditDeleted(false);
    setEditError(null);
    setRecapture(null);
  }, [accountGen]);

  const closeModal = (): void => {
    if (savingEdit) return;
    recaptureSeqRef.current += 1;
    editTokenRef.current += 1;
    saveSeqRef.current += 1;
    closeFeedbackManager();
  };

  const requestClose = (): void => {
    closeModal();
  };

  useTopLayerEscape(true, requestClose, () => composingRef.current || savingEdit);

  const closeOnBackdrop = (event: MouseEvent<HTMLDivElement>): void => {
    if (event.target === event.currentTarget) closeModal();
  };

  const totalPages = Math.max(1, Math.ceil(total / Math.max(1, limit)));
  const currentPage = Math.min(totalPages, Math.floor(offset / Math.max(1, limit)) + 1);
  const activeItem = useMemo(() => {
    if (detail && (!activeId || detail.id === activeId)) return detail;
    return activeId ? items.find((item) => item.id === activeId) ?? null : null;
  }, [detail, activeId, items]);

  function openView(item: DismissFeedbackItem): void {
    setActionError(null);
    setRecapture(null);
    setActiveId(item.id);
    setView('detail');
    void openFeedbackDetail(item.id);
  }

  function openEdit(item: DismissFeedbackItem): void {
    editTokenRef.current += 1;
    setActionError(null);
    setRecapture(null);
    setActiveId(item.id);
    setEditDraft(item.reason);
    setEditBaseRevision(item.revision);
    editLatestRevisionRef.current = item.revision;
    setEditConflict(false);
    setEditDeleted(false);
    setEditError(null);
    setView('edit');
    void openFeedbackDetail(item.id);
  }

  function backToList(): void {
    recaptureSeqRef.current += 1;
    editTokenRef.current += 1;
    saveSeqRef.current += 1;
    setView('list');
    setActiveId(null);
    setRecapture(null);
    setActionError(null);
    closeFeedbackDetail();
  }

  async function handleDelete(item: DismissFeedbackItem): Promise<void> {
    if (deleteBusyId) return;
    const startedAccount = liveAccountKey();
    const startedAccountGen = liveAccountGen();
    if (!startedAccount) {
      setActionError('当前微信账号已切换');
      return;
    }
    const seq = ++deleteSeqRef.current;
    setActionError(null);
    setDeleteBusyId(item.id);
    const stillCurrent = (): boolean =>
      seq === deleteSeqRef.current &&
      liveAccountKey() === startedAccount &&
      liveAccountGen() === startedAccountGen;
    try {
      await deleteDismissFeedback(item.id, item.revision);
      if (!stillCurrent()) return;
      if (activeId === item.id) {
        setRecapture(null);
        backToList();
      }
    } catch (err) {
      if (!stillCurrent()) return;
      const parsed = parseCoreError(err);
      if (parsed.code === 'ACCOUNT_CHANGED') return;
      setActionError(parsed.code === 'FEEDBACK_CHANGED' ? '记录已修改，请重试' : parsed.message || '删除失败');
    } finally {
      if (seq === deleteSeqRef.current) setDeleteBusyId(null);
    }
  }

  async function handleSaveEdit(): Promise<void> {
    if (savingEdit || !activeId) return;
    if (editDeleted) {
      // The record was already reported as externally deleted: keep the one
      // clear deleted status without firing another doomed save or duplicate prompt.
      setEditError(null);
      return;
    }
    const clean = editDraft.trim();
    if (!clean) {
      setEditError('请填写原因');
      return;
    }
    if (countCodePoints(clean) > DISMISS_REASON_MAX) {
      setEditError('原因最多 160 个字');
      return;
    }
    const startedAccount = liveAccountKey();
    const startedAccountGen = liveAccountGen();
    if (!startedAccount) {
      setEditError('当前微信账号已切换');
      return;
    }
    const startedEditToken = editTokenRef.current;
    const seq = ++saveSeqRef.current;
    const stillCurrent = (): boolean =>
      seq === saveSeqRef.current &&
      editTokenRef.current === startedEditToken &&
      liveAccountKey() === startedAccount &&
      liveAccountGen() === startedAccountGen;
    const detailDeletedExternally = (): boolean => {
      const store = useAppStore.getState();
      return store.feedbackDetailId === null || store.feedbackDetailError === '记录已被删除';
    };
    const markDeleted = (): void => {
      editTokenRef.current += 1;
      saveSeqRef.current += 1;
      setSavingEdit(false);
      setEditDeleted(true);
      setEditError(null);
    };
    setSavingEdit(true);
    setEditError(null);
    try {
      const updated = await updateDismissFeedback(activeId, {
        reason: clean,
        revision: editBaseRevision,
      });
      if (!stillCurrent()) return;
      if (detailDeletedExternally()) {
        // Reconnect 404 / external deletion already marked this record deleted;
        // keep the local draft and the single deleted status.
        markDeleted();
        return;
      }
      editLatestRevisionRef.current = updated.revision;
      setEditBaseRevision(updated.revision);
      setEditConflict(false);
      setEditDeleted(false);
      setView('detail');
      void openFeedbackDetail(activeId);
    } catch (err) {
      if (!stillCurrent()) return;
      if (detailDeletedExternally()) {
        markDeleted();
        return;
      }
      const parsed = parseCoreError(err);
      if (parsed.code === 'FEEDBACK_CHANGED') {
        setEditConflict(true);
        // The draft stays intact; a subsequent explicit save uses the latest revision.
        const latest = await useAppStore.getState().refreshFeedbackDetail(activeId);
        if (!stillCurrent()) return;
        const latestRevision = latest?.revision ?? useAppStore.getState().feedbackDetail?.revision ?? editLatestRevisionRef.current;
        if (latestRevision > editLatestRevisionRef.current) {
          editLatestRevisionRef.current = latestRevision;
        }
        if (latestRevision > editBaseRevision) {
          setEditBaseRevision(latestRevision);
        }
      } else if (parsed.code === 'ACCOUNT_CHANGED') {
        setEditError('当前微信账号已切换');
      } else if (parsed.code === 'NOT_FOUND' || parsed.status === 404) {
        editTokenRef.current += 1;
        setEditDeleted(true);
        setEditError(null);
      } else {
        setEditError(parsed.message || '保存失败');
      }
    } finally {
      if (seq === saveSeqRef.current) setSavingEdit(false);
    }
  }

  async function startRecapture(item: DismissFeedbackItem): Promise<void> {
    const startedAccount = liveAccountKey();
    const startedAccountGen = liveAccountGen();
    if (!startedAccount) {
      recaptureSeqRef.current += 1;
      setRecapture(null);
      return;
    }
    const seq = ++recaptureSeqRef.current;
    const stillCurrent = (): boolean =>
      recaptureSeqRef.current === seq &&
      liveAccountKey() === startedAccount &&
      liveAccountGen() === startedAccountGen;
    setRecapture({
      id: item.id,
      revision: item.revision,
      accountKey: startedAccount,
      accountGen: startedAccountGen,
      preview: null,
      loading: true,
      legacyChecked: false,
      error: null,
    });
    try {
      const preview = await getDismissFeedbackRecapturePreview(item.id);
      if (!stillCurrent()) return;
      setRecapture({
        id: item.id,
        revision: preview.revision,
        accountKey: startedAccount,
        accountGen: startedAccountGen,
        preview,
        loading: false,
        legacyChecked: false,
        error: null,
      });
    } catch (err) {
      if (!stillCurrent()) return;
      const parsed = parseCoreError(err);
      setRecapture({
        id: item.id,
        revision: item.revision,
        accountKey: startedAccount,
        accountGen: startedAccountGen,
        preview: null,
        loading: false,
        legacyChecked: false,
        error: parsed.message || '重新关联失败',
      });
    }
  }

  async function confirmRecapture(): Promise<void> {
    if (!recapture || !recapture.preview || recapture.loading) return;
    if (
      !recapture.accountKey ||
      recapture.accountKey !== liveAccountKey() ||
      recapture.accountGen !== liveAccountGen()
    ) {
      recaptureSeqRef.current += 1;
      setRecapture(null);
      return;
    }
    const preview = recapture.preview;
    const legacyRequired =
      preview.contextStatus === 'legacy_unverified' ||
      activeItem?.contextStatus === 'legacy_unverified';
    if (legacyRequired && !recapture.legacyChecked) {
      setRecapture({ ...recapture, error: '请先确认附带旧片段' });
      return;
    }
    const seq = ++recaptureSeqRef.current;
    const startedAccount = recapture.accountKey;
    const startedAccountGen = recapture.accountGen;
    const stillCurrent = (): boolean =>
      recaptureSeqRef.current === seq &&
      liveAccountKey() === startedAccount &&
      liveAccountGen() === startedAccountGen;
    setRecapture({ ...recapture, loading: true, error: null });
    try {
      await recaptureDismissFeedback(recapture.id, {
        revision: preview.revision,
        expected_context_digest: preview.contextDigest,
        include_legacy_context: legacyRequired ? true : false,
      });
      if (!stillCurrent()) return;
      setRecapture(null);
    } catch (err) {
      if (!stillCurrent()) return;
      const parsed = parseCoreError(err);
      if (parsed.code === 'CONTEXT_CHANGED') {
        setRecapture({ ...recapture, loading: false, error: '关联聊天已更新，请重新确认', preview: null });
        void rePreviewRecapture(recapture.id, recapture.revision);
      } else {
        setRecapture({ ...recapture, loading: false, error: parsed.message || '重新关联失败' });
      }
    }
  }

  async function rePreviewRecapture(id: string, fallbackRevision: number): Promise<void> {
    const startedAccount = liveAccountKey();
    const startedAccountGen = liveAccountGen();
    if (!startedAccount) {
      recaptureSeqRef.current += 1;
      setRecapture(null);
      return;
    }
    const seq = ++recaptureSeqRef.current;
    const stillCurrent = (): boolean =>
      recaptureSeqRef.current === seq &&
      liveAccountKey() === startedAccount &&
      liveAccountGen() === startedAccountGen;
    try {
      const preview = await getDismissFeedbackRecapturePreview(id);
      if (!stillCurrent()) return;
      setRecapture({
        id,
        revision: preview.revision,
        accountKey: startedAccount,
        accountGen: startedAccountGen,
        preview,
        loading: false,
        legacyChecked: false,
        error: null,
      });
    } catch (err) {
      if (!stillCurrent()) return;
      setRecapture({
        id,
        revision: fallbackRevision,
        accountKey: startedAccount,
        accountGen: startedAccountGen,
        preview: null,
        loading: false,
        legacyChecked: false,
        error: parseCoreError(err).message || '重新关联失败',
      });
    }
  }

  function renderRecapturePanel(): ReactNode {
    if (!recapture || recapture.accountKey !== accountKey || recapture.accountGen !== accountGen) return null;
    const preview = recapture.preview;
    const legacyRequired =
      preview?.contextStatus === 'legacy_unverified' ||
      activeItem?.contextStatus === 'legacy_unverified';
    return (
      <div className="qq-feedback-recapture" role="group" aria-label="重新关联聊天">
        <div className="qq-feedback-recapture__head">
          <strong>重新关联聊天</strong>
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--ghost"
            disabled={recapture.loading}
            onClick={() => {
              recaptureSeqRef.current += 1;
              setRecapture(null);
            }}
          >
            取消
          </button>
        </div>
        {recapture.loading && !preview ? <p className="qq-dismiss-status">读取中…</p> : null}
        {recapture.error ? (
          <p className="qq-form-error" role="alert">
            {recapture.error}
          </p>
        ) : null}
        {preview ? (
          <>
            {preview.messages.length > 0 ? (
              <ul className="qq-dismiss-snippets">
                {preview.messages.map((message, index) => (
                  <li
                    key={`${message.seq}-${index}`}
                    className={`qq-dismiss-snippet${message.isAnchor ? ' is-anchor' : ''}`}
                  >
                    <span className="qq-dismiss-snippet__role">{contextRoleLabel(message)}</span>
                    <span className="qq-dismiss-snippet__text">{message.content}</span>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="qq-dismiss-status">{contextStatusLabel(preview.contextStatus)}</p>
            )}
            {legacyRequired ? (
              <label className="qq-dismiss-check qq-dismiss-check--inline">
                <input
                  type="checkbox"
                  checked={recapture.legacyChecked}
                  disabled={recapture.loading}
                  onChange={(event) =>
                    setRecapture({ ...recapture, legacyChecked: event.target.checked, error: null })
                  }
                />
                <span>附带此旧片段</span>
              </label>
            ) : null}
            <div className="qq-dialog__actions">
              <button
                type="button"
                className="qq-btn qq-btn--sm qq-btn--primary"
                disabled={recapture.loading || (legacyRequired && !recapture.legacyChecked)}
                onClick={() => void confirmRecapture()}
              >
                {recapture.loading ? '处理中…' : '确认重新关联'}
              </button>
            </div>
          </>
        ) : null}
      </div>
    );
  }

  function renderSnippets(item: DismissFeedbackItem): ReactNode {
    if (item.messages.length === 0) return null;
    return (
      <ul className="qq-dismiss-snippets qq-feedback-detail__snippets">
        {item.messages.map((message, index) => (
          <li
            key={`${message.seq}-${index}`}
            className={`qq-dismiss-snippet${message.isAnchor ? ' is-anchor' : ''}`}
          >
            <span className="qq-dismiss-snippet__role">{contextRoleLabel(message)}</span>
            <span className="qq-dismiss-snippet__text">{message.content}</span>
          </li>
        ))}
      </ul>
    );
  }

  return (
    <div
      className="qq-dialog-backdrop qq-feedback-manager-backdrop"
      onMouseDown={closeOnBackdrop}
    >
      <div
        ref={rootRef}
        className="qq-dialog qq-feedback-manager"
        role="dialog"
        aria-modal="true"
        aria-label="非待办记录"
        onMouseDown={(event) => event.stopPropagation()}
      >
        <header className="qq-dialog__titlebar">
          <span className="qq-dialog__title-icon" aria-hidden="true">
            <Glyph name="chat" size={14} />
          </span>
          <span className="qq-dialog__title">非待办记录</span>
          <button
            type="button"
            className="qq-dialog__close"
            aria-label="关闭非待办记录"
            title="关闭 (Esc)"
            disabled={savingEdit}
            onClick={closeModal}
          >
            <Glyph name="close" size={11} />
          </button>
        </header>

        {view === 'list' ? (
          <>
            <div className="qq-feedback-manager__bar">
              <input
                ref={searchRef}
                type="search"
                className="qq-input qq-feedback-search"
                aria-label="搜索非待办记录"
                placeholder="搜索标题、原因或群名"
                value={query}
                onChange={(event) => void refreshFeedbackList({ q: event.target.value, offset: 0 })}
                autoComplete="off"
                spellCheck={false}
              />
              <select
                className="qq-input qq-feedback-group-filter"
                aria-label="按群筛选"
                value={talker}
                onChange={(event) => void refreshFeedbackList({ talker: event.target.value, offset: 0 })}
              >
                <option value="">全部群聊</option>
                {talks.map((item) => (
                  <option key={item.talker} value={item.talker}>
                    {item.talkerName || item.talker}
                  </option>
                ))}
              </select>
            </div>
            {actionError ? (
              <p className="qq-form-error qq-feedback-manager__error" role="alert">
                {actionError}
              </p>
            ) : null}
            {listError ? (
              <p className="qq-form-error qq-feedback-manager__error" role="alert">
                {listError}
              </p>
            ) : null}
            <div className="qq-dialog__body qq-feedback-manager__body">
              {loading && items.length === 0 ? <p className="qq-dismiss-status">读取中…</p> : null}
              {!loading && items.length === 0 && !listError ? (
                <p className="qq-feedback-empty">暂无记录</p>
              ) : null}
              <ul className="qq-feedback-list">
                {items.map((item) => (
                  <li key={item.id} className="qq-feedback-row" data-feedback-id={item.id}>
                    <div className="qq-feedback-row__main">
                      <div className="qq-feedback-row__meta">
                        <span className="qq-feedback-row__group">
                          {item.sourceTalkerName || item.sourceTalker || '未知群聊'}
                        </span>
                        <span className="qq-feedback-row__date">{feedbackDate(item.updatedAt)}</span>
                        <span
                          className={`qq-feedback-status qq-feedback-status--${item.contextStatus}`}
                          data-context-status={item.contextStatus}
                        >
                          {contextStatusLabel(item.contextStatus)}
                        </span>
                      </div>
                      <p className="qq-feedback-row__title" title={item.taskTitle}>
                        {item.taskTitle}
                      </p>
                      <p className="qq-feedback-row__reason" title={item.reason}>
                        {item.reason}
                      </p>
                    </div>
                    <div className="qq-feedback-row__actions">
                      <button
                        type="button"
                        className="qq-btn qq-btn--sm"
                        onClick={() => openView(item)}
                      >
                        查看
                      </button>
                      <button
                        type="button"
                        className="qq-btn qq-btn--sm"
                        onClick={() => openEdit(item)}
                      >
                        编辑
                      </button>
                      {canRecapture(item) ? (
                        <button
                          type="button"
                          className="qq-btn qq-btn--sm"
                          disabled={deleteBusyId === item.id}
                          onClick={() => void startRecapture(item)}
                        >
                          重新关联聊天
                        </button>
                      ) : null}
                      <button
                        type="button"
                        className="qq-btn qq-btn--sm qq-btn--danger"
                        disabled={deleteBusyId === item.id}
                        onClick={() => void handleDelete(item)}
                      >
                        {deleteBusyId === item.id ? '删除中…' : '删除'}
                      </button>
                    </div>
                  </li>
                ))}
              </ul>
              {recapture && (view === 'list' || view === 'detail')
                ? renderRecapturePanel()
                : null}
            </div>
            <footer className="qq-dialog__foot qq-feedback-manager__foot">
              <span className="qq-dialog__foot-hint">
                {total} 条{total > limit ? ` · 第 ${currentPage} / ${totalPages} 页` : ''}
              </span>
              <div className="qq-dialog__actions">
                <button
                  type="button"
                  className="qq-btn qq-btn--sm"
                  disabled={loading || offset <= 0}
                  onClick={() => void refreshFeedbackList({ offset: Math.max(0, offset - limit) })}
                >
                  上一页
                </button>
                <button
                  type="button"
                  className="qq-btn qq-btn--sm"
                  disabled={loading || offset + limit >= total}
                  onClick={() => void refreshFeedbackList({ offset: offset + limit })}
                >
                  下一页
                </button>
              </div>
            </footer>
          </>
        ) : null}

        {view === 'detail' ? (
          <>
            <div className="qq-dialog__body qq-feedback-manager__body qq-feedback-detail">
              <div className="qq-feedback-detail__toolbar">
                <button
                  type="button"
                  className="qq-btn qq-btn--sm qq-btn--ghost"
                  onClick={backToList}
                >
                  ‹ 返回
                </button>
                {activeItem ? (
                  <div className="qq-feedback-detail__toolbar-actions">
                    <button
                      type="button"
                      className="qq-btn qq-btn--sm"
                      onClick={() => openEdit(activeItem)}
                    >
                      编辑
                    </button>
                    {canRecapture(activeItem) ? (
                      <button
                        type="button"
                        className="qq-btn qq-btn--sm"
                        onClick={() => void startRecapture(activeItem)}
                      >
                        重新关联聊天
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className="qq-btn qq-btn--sm qq-btn--danger"
                      disabled={deleteBusyId === activeItem.id}
                      onClick={() => void handleDelete(activeItem)}
                    >
                      {deleteBusyId === activeItem.id ? '删除中…' : '删除'}
                    </button>
                  </div>
                ) : null}
              </div>
              {actionError ? (
                <p className="qq-form-error" role="alert">
                  {actionError}
                </p>
              ) : null}
              {detailLoading && !activeItem ? <p className="qq-dismiss-status">读取中…</p> : null}
              {detailError && !activeItem ? (
                <p className="qq-form-error" role="alert">
                  {detailError}
                </p>
              ) : null}
              {activeItem ? (
                <div className="qq-feedback-detail__content">
                  <div className="qq-feedback-detail__meta">
                    <span className="qq-feedback-row__group">
                      {activeItem.sourceTalkerName || activeItem.sourceTalker || '未知群聊'}
                    </span>
                    <span className="qq-feedback-row__date">{feedbackDate(activeItem.updatedAt)}</span>
                    <span
                      className={`qq-feedback-status qq-feedback-status--${activeItem.contextStatus}`}
                      data-context-status={activeItem.contextStatus}
                    >
                      {contextStatusLabel(activeItem.contextStatus)}
                    </span>
                  </div>
                  <h3 className="qq-feedback-detail__title">{activeItem.taskTitle}</h3>
                  <p className="qq-feedback-detail__reason">{activeItem.reason}</p>
                  {renderSnippets(activeItem)}
                  {recapture && recapture.id === activeItem.id ? renderRecapturePanel() : null}
                </div>
              ) : null}
            </div>
          </>
        ) : null}

        {view === 'edit' ? (
          <>
            <div className="qq-dialog__body qq-feedback-manager__body qq-feedback-edit">
              {editConflict && !editDeleted ? (
                <p className="qq-feedback-conflict" role="status">
                  记录已修改，草稿已保留
                </p>
              ) : null}
              {editDeleted ? (
                <p className="qq-feedback-conflict" role="status">
                  记录已被删除
                </p>
              ) : null}
              <div className="qq-dismiss-reason-field">
                <div className="qq-dismiss-label-row">
                  <label htmlFor="feedback-edit-reason" className="qq-dismiss-label">
                    原因
                  </label>
                  <span className="qq-form-counter" aria-label="字数统计">
                    {countCodePoints(editDraft)}/{DISMISS_REASON_MAX}
                  </span>
                </div>
                <textarea
                  id="feedback-edit-reason"
                  className="qq-input qq-textarea qq-dismiss-reason"
                  rows={4}
                  value={editDraft}
                  disabled={savingEdit}
                  onChange={(event) => setEditDraft(clampCodePoints(event.target.value, DISMISS_REASON_MAX))}
                  onCompositionStart={() => {
                    composingRef.current = true;
                  }}
                  onCompositionEnd={() => {
                    composingRef.current = false;
                  }}
                  onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) => {
                    if (composingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
                    if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
                      event.preventDefault();
                      void handleSaveEdit();
                    }
                  }}
                  autoComplete="off"
                  spellCheck={false}
                />
              </div>
              {editError ? (
                <p className="qq-form-error" role="alert">
                  {editError}
                </p>
              ) : null}
            </div>
            <footer className="qq-dialog__foot qq-feedback-manager__foot">
              <span className="qq-dialog__foot-hint" />
              <div className="qq-dialog__actions">
                <button
                  type="button"
                  className="qq-btn qq-btn--sm"
                  disabled={savingEdit}
                  onClick={() => {
                    editTokenRef.current += 1;
                    saveSeqRef.current += 1;
                    if (editDeleted) {
                      backToList();
                      return;
                    }
                    setView('detail');
                    setEditError(null);
                    setEditConflict(false);
                    setEditDeleted(false);
                  }}
                >
                  取消
                </button>
                <button
                  type="button"
                  className="qq-btn qq-btn--primary qq-btn--sm"
                  disabled={savingEdit || editDeleted}
                  onClick={() => void handleSaveEdit()}
                >
                  {savingEdit ? '保存中…' : '保存'}
                </button>
              </div>
            </footer>
          </>
        ) : null}
      </div>
    </div>
  );
}

export default FeedbackManagerModal;
