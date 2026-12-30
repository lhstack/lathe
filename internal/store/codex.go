package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"lathe/internal/events"
)

// Each Lathe turn owns a checkpoint, keyed by the immutable input ID. Do not
// skip over a missing checkpoint: an intervening non-Codex turn changes history.
// No model credentials, paths to rollouts, prompts or tool results belong here.
type CodexBinding struct {
	ModelID                              string
	ThreadID, TurnID, Fingerprint, Scope string
	FirstTurnID, ForkBefore, ForkThrough string
	Before, Total                        events.CodexTokens
	Context, Window                      int64
	Reasoning                            int64
}

const codexHead = "codex:head:"
const codexItems = "codex:items:"

// CodexInput returns only the latest input identity;
// manual compaction must not load the transcript or construct a second prompt.
func (s *Store) CodexInput(ctx context.Context, session string) (Message, error) {
	m := Message{SessionID: session}
	err := s.db.QueryRowContext(ctx, `SELECT id,seq,role FROM messages WHERE session_id=? AND role IN ('user','task') ORDER BY seq DESC LIMIT 1`, session).Scan(&m.ID, &m.Seq, &m.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	return m, err
}

func (s *Store) CodexCheckpoint(ctx context.Context, input Message, previous bool) (CodexBinding, error) {
	id := input.ID
	if previous {
		err := s.db.QueryRowContext(ctx, `SELECT id FROM messages WHERE session_id=? AND seq<? AND role IN ('user','task') ORDER BY seq DESC LIMIT 1`, input.SessionID, input.Seq).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return CodexBinding{}, nil
		}
		if err != nil {
			return CodexBinding{}, err
		}
	}
	var b CodexBinding
	err := s.readExtra(ctx, input.SessionID, codexHead+id, &b)
	if previous {
		b.FirstTurnID = ""
		b.Reasoning = 0
	}
	return b, err
}

func (s *Store) BindCodexTurn(ctx context.Context, input Message, b CodexBinding) error {
	if input.ID == "" || !isTurnStart(input.Role) || b.ThreadID == "" || b.TurnID == "" || b.Fingerprint == "" {
		return errors.New("store: missing Codex turn identity")
	}
	return s.writeExtra(ctx, input.SessionID, codexHead+input.ID, b)
}

func (s *Store) CodexCards(ctx context.Context, input Message) ([]events.Tool, error) {
	var cards []events.Tool
	err := s.readExtra(ctx, input.SessionID, codexItems+input.ID, &cards)
	return cards, err
}

func (s *Store) SaveCodexCards(ctx context.Context, input Message, cards []events.Tool) error {
	return s.writeExtra(ctx, input.SessionID, codexItems+input.ID, cards)
}

// SettleCodex accounts even a turn with no assistant text. Read the persisted
// cursor under the same immediate write transaction as the charge. A stale
// callback cannot advance a new binding, even after a failed commit or retry.
func (s *Store) SettleCodex(ctx context.Context, input Message, binding CodexBinding, total events.CodexTokens, used, window int64) (CodexBinding, events.CodexTokens, error) {
	var delta events.CodexTokens
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return binding, delta, err
	}
	defer tx.Rollback()
	key := codexHead + input.ID
	b, err := codexHeadTx(ctx, tx, input.SessionID, key)
	if err != nil {
		return binding, delta, err
	}
	if b.ThreadID == "" || b.ThreadID != binding.ThreadID || b.TurnID != binding.TurnID || b.ForkBefore != "" || b.ForkThrough != "" {
		return binding, delta, errors.New("store: stale Codex turn")
	}
	old := b.Total
	if total.Input < old.Input || total.Output < old.Output || total.Total < old.Total || total.Cached < old.Cached || total.CacheWrite < old.CacheWrite || total.Reasoning < old.Reasoning {
		return b, delta, errors.New("Codex 线程累计用量回退，已保留原结算位置")
	}
	if window == 0 {
		window = b.Window
	}
	if total == old && used == b.Context && window == b.Window {
		return b, delta, nil
	}
	d := events.CodexTokens{Input: total.Input - old.Input, Output: total.Output - old.Output, Cached: total.Cached - old.Cached, CacheWrite: total.CacheWrite - old.CacheWrite, Reasoning: total.Reasoning - old.Reasoning, Total: total.Total - old.Total}
	res, err := tx.ExecContext(ctx, `UPDATE messages SET prompt_tokens=prompt_tokens+?,completion_tokens=completion_tokens+?,cached_tokens=COALESCE(cached_tokens,0)+?,cache_write_tokens=COALESCE(cache_write_tokens,0)+? WHERE session_id=? AND id=? AND seq=? AND role IN ('user','task') AND usage_inherited=0`, d.Input, d.Output, d.Cached, d.CacheWrite, input.SessionID, input.ID, input.Seq)
	if err != nil {
		return binding, delta, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return binding, delta, errors.Join(err, ErrNotFound)
	}
	b.Total, b.Context, b.Window = total, used, window
	b.Reasoning += d.Reasoning
	if err = writeSessionExtra(ctx, tx, input.SessionID, key, b); err != nil {
		return binding, delta, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sessions SET context_used=? WHERE id=?`, used, input.SessionID); err != nil {
		return binding, delta, err
	}
	if err = tx.Commit(); err != nil {
		return binding, delta, err
	}
	return b, d, nil
}

func codexHeadTx(ctx context.Context, tx *sql.Tx, session, key string) (CodexBinding, error) {
	var b CodexBinding
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT payload FROM session_extras WHERE session_id=? AND kind=?`, session, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal([]byte(raw), &b); err != nil {
		return b, fmt.Errorf("store: decode Codex checkpoint: %w", err)
	}
	return b, nil
}

// Copy a closed boundary, never a mutable thread. If a branch splits an ADK
// tool batch, there is no matching Codex turn boundary: rebuild from visible
// history rather than accidentally inheriting the rest of the turn.
func copyCodexTx(ctx context.Context, tx *sql.Tx, source string, old Message, copy Message, lastSeq int64) error {
	b, err := codexHeadTx(ctx, tx, source, codexHead+old.ID)
	if err != nil {
		return err
	}
	if b.ThreadID == "" && len(old.NativeItems) == 0 {
		return nil
	}
	var end int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(seq),0) FROM messages WHERE session_id=? AND seq>? AND role IN ('user','task')`, source, old.Seq).Scan(&end); err != nil {
		return err
	}
	if end == 0 || end > lastSeq {
		var split bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE session_id=? AND seq>? AND (?=0 OR seq<?))`, source, lastSeq, end, end).Scan(&split); err != nil {
			return err
		}
		if split {
			return nil
		}
	}
	if len(old.NativeItems) > 0 {
		cards := old.NativeItems
		for i := range cards {
			cards[i].SessionID, cards[i].UserSeq = copy.SessionID, copy.Seq
		}
		if err := writeSessionExtra(ctx, tx, copy.SessionID, codexItems+copy.ID, cards); err != nil {
			return err
		}
	}
	if b.TurnID == "" {
		return nil
	}
	b.ForkThrough = b.TurnID
	return writeSessionExtra(ctx, tx, copy.SessionID, codexHead+copy.ID, b)
}

// Dropping a turn invalidates all later checkpoints. The surviving prefix is
// immutable too: the server still has the deleted suffix in the old thread.
func cutCodexTx(ctx context.Context, tx *sql.Tx, session string, start, end, redo int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_extras WHERE session_id=? AND (kind IN (SELECT 'codex:head:'||id FROM messages WHERE session_id=? AND seq>=?) OR kind IN (SELECT 'codex:items:'||id FROM messages WHERE session_id=? AND seq>=? AND (?=0 OR seq<?)))`, session, session, start, session, start, end, end); err != nil {
		return err
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE session_id=? AND seq<? AND role IN ('user','task') ORDER BY seq DESC LIMIT 1`, session, start).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	key := codexHead + id
	b, err := codexHeadTx(ctx, tx, session, key)
	if err != nil || b.ThreadID == "" {
		return err
	}
	if redo > 0 {
		if b.FirstTurnID == "" {
			return errors.New("store: missing Codex regeneration boundary")
		}
		b.ForkBefore, b.ForkThrough = b.FirstTurnID, ""
		b.Total, b.Context, b.TurnID = b.Before, 0, ""
		if _, err = tx.ExecContext(ctx, `DELETE FROM session_extras WHERE session_id=? AND kind=?`, session, codexItems+id); err != nil {
			return err
		}
		// A regenerated inherited input starts its own accounting. Never bill
		// a copied parent charge; preserve costs already incurred locally.
		if _, err = tx.ExecContext(ctx, `UPDATE messages SET usage_inherited=0,prompt_tokens=0,completion_tokens=0,cached_tokens=NULL,cache_write_tokens=NULL WHERE session_id=? AND id=? AND usage_inherited=1`, session, id); err != nil {
			return err
		}
	} else if b.TurnID != "" {
		b.ForkThrough = b.TurnID
	}
	return writeSessionExtra(ctx, tx, session, key, b)
}
