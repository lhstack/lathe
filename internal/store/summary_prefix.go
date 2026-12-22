package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SummaryPrefix 是在有序事件流上确认过的输入边界，而非摘要生成结束时的 MAX(seq)。
// 首次调用和自然回答后的引导排除整批待发输入（task / steer 取整批第一条）；
// 工具续调覆盖到最后一条已交付结果。两者都不跨过后续新写入的消息。
type SummaryPrefix struct {
	TurnSeq    int64
	PendingSeq int64
	ToolSeq    int64
}

func (s *Store) MarkAutoSummary(ctx context.Context, sessionID, text string, prefix SummaryPrefix) (SessionSummary, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SessionSummary{}, fmt.Errorf("store: begin auto summary: %w", err)
	}
	defer tx.Rollback()
	if prefix.TurnSeq <= 0 || prefix.PendingSeq < prefix.TurnSeq {
		return SessionSummary{}, errors.New("store: missing summary input boundary")
	}
	// 持久化只能信任本轮已交付的完整批次，不能用一个未来序号遮住后续消息。
	// 已删除的摘要原文仍占用旧序号。上一轮的有效交接也在本次输入里，
	// 所以整轮边界不能随原文删除而回退。
	// 整轮压缩可能发生在本轮引导之前，但不能盖过这批输入；工具批次不得从中截断。
	var whole int64
	err = tx.QueryRowContext(ctx, `SELECT MAX(summarized_until,
		CASE WHEN summary_through < ?2 THEN summary_through ELSE 0 END,
		COALESCE((SELECT MAX(seq) FROM messages WHERE session_id=?1 AND seq<?2), 0))
		FROM sessions WHERE id=?1 AND summarized_until < ?3
		AND EXISTS (SELECT 1 FROM messages WHERE session_id=?1 AND seq=?2 AND role IN ('user','task'))
		AND (?3=?2 OR EXISTS (SELECT 1 FROM messages WHERE session_id=?1 AND seq=?3 AND role='steer'))
		AND (?4<=?3 OR (
			EXISTS (SELECT 1 FROM messages WHERE session_id=?1 AND seq=?4 AND role='tool')
			AND COALESCE((SELECT role FROM messages WHERE session_id=?1 AND seq>?4 ORDER BY seq LIMIT 1), '') <> 'tool'))
		AND NOT EXISTS (SELECT 1 FROM messages WHERE session_id=?1 AND seq>?2 AND seq<=MAX(?3,?4) AND role IN ('user','task'))`,
		sessionID, prefix.TurnSeq, prefix.PendingSeq, prefix.ToolSeq).Scan(&whole)
	if err != nil {
		return SessionSummary{}, fmt.Errorf("store: verify summary prefix: %w", err)
	}
	through := whole
	if prefix.ToolSeq > prefix.PendingSeq {
		through = prefix.ToolSeq
	} else if prefix.PendingSeq > prefix.TurnSeq {
		through, err = maxSeqTx(ctx, tx, sessionID, prefix.PendingSeq)
		if err != nil {
			return SessionSummary{}, err
		}
	}
	if through == 0 || text == "" {
		return SessionSummary{}, errors.New("store: empty auto summary prefix")
	}
	state := SessionSummary{Summary: text, SummarizedUntil: whole, SummaryThrough: through}
	if err := commitSummaryTx(ctx, tx, sessionID, state); err != nil {
		return SessionSummary{}, err
	}
	return state, nil
}

func commitSummaryTx(ctx context.Context, tx *sql.Tx, sessionID string, state SessionSummary) error {
	// 不允许一次不完整的压缩把已有交接退回到更早的前缀。
	res, err := tx.ExecContext(ctx, `UPDATE sessions SET summary=?, summarized_until=?, summary_through=?, updated_at=?
		WHERE id=? AND MAX(summarized_until, summary_through)<=?`, state.Summary, state.SummarizedUntil,
		state.SummaryThrough, time.Now().UnixMilli(), sessionID, state.CoveredUntil())
	if err != nil {
		return fmt.Errorf("store: mark summarized: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("store: summary prefix changed")
	}
	return tx.Commit()
}

// 删除摘要覆盖区的原文不改变模型输入。若有可见行被移除，只使其后方助手的
// 锚点失效，不清空计费字段，也不影响被删轮次之前的有效锚点。
func invalidateDeletedContext(ctx context.Context, tx *sql.Tx, id string, start, end int64) error {
	var through int64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(summarized_until,summary_through) FROM sessions WHERE id=?`, id).Scan(&through); err != nil {
		return err
	}
	last, err := maxSeqTx(ctx, tx, id, end)
	if err != nil {
		return err
	}
	if last <= through {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE messages SET context_tokens=0 WHERE session_id=? AND seq>? AND role='assistant'`, id, start); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE sessions SET context_used=0 WHERE id=?`, id)
	return err
}

// 分支会压紧序号，必须在改写原序号前映射两个边界。切在摘要内部时不能把
// 分支点之后的内容带过来，退回原文，且不再信任可能来自旧交接的水位。
func copySummaryTx(ctx context.Context, tx *sql.Tx, sourceID, newID string, copies []Message) error {
	if len(copies) == 0 {
		return nil
	}
	state, err := scanSummary(tx.QueryRowContext(ctx, summaryQuery, sourceID))
	if err != nil || state.Summary == "" {
		return err
	}
	if copies[len(copies)-1].Seq < state.CoveredUntil() {
		for i := range copies {
			if copies[i].Role == "assistant" {
				copies[i].ContextTokens = new(int)
			}
		}
		return nil
	}
	var whole, through int
	for i, msg := range copies {
		if msg.Seq <= state.SummarizedUntil {
			whole = i + 1
		}
		if msg.Seq <= state.CoveredUntil() {
			through = i + 1
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE sessions SET summary=?, summarized_until=?, summary_through=? WHERE id=?`,
		state.Summary, whole, through, newID)
	return err
}
