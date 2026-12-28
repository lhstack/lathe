package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestSessionProgressMigration(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	legacy, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "agent.db")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,title TEXT NOT NULL,provider_id TEXT NOT NULL DEFAULT '',model_id TEXT NOT NULL DEFAULT '',reasoning TEXT NOT NULL DEFAULT '',approval TEXT NOT NULL DEFAULT 'suggest',work_dir TEXT NOT NULL DEFAULT '',pinned INTEGER NOT NULL DEFAULT 0,summary TEXT NOT NULL DEFAULT '',summarized_until INTEGER NOT NULL DEFAULT 0,created_at INTEGER NOT NULL,updated_at INTEGER NOT NULL);INSERT INTO sessions(id,title,created_at,updated_at) VALUES('s','旧会话',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var todos, asks, title string
	if err := db.db.QueryRow(`SELECT title,todo_json,pending_asks FROM sessions WHERE id='s'`).Scan(&title, &todos, &asks); err != nil || title != "旧会话" || todos != "[]" || asks != "[]" {
		t.Fatal(title, todos, asks, err)
	}
	if err := db.SaveTodos(ctx, "s", []string{"test"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSessionAsks(ctx, "s", []SessionAsk{{RequestID: "ask-1", Question: "测试"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var data []string
	if err := db.LoadTodos(ctx, "s", &data); err != nil || len(data) != 1 || data[0] != "test" {
		t.Fatal(data, err)
	}
	if id, err := db.SessionForAsk(ctx, "ask-1"); err != nil || id != "s" {
		t.Fatal(id, err)
	}
}

func TestSessionAskTurnBoundaries(t *testing.T) {
	for _, op := range []string{"send", "regenerate", "delete", "cancel", "clear"} {
		t.Run(op, func(t *testing.T) {
			ctx, db := t.Context(), newTestStore(t)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			_, err := db.CreateSession(ctx, Session{ID: "s"})
			must(err)
			for _, msg := range []Message{{ID: "prior", Role: "user"}, {ID: "input", Role: "user"}, {ID: "reply", Role: "assistant"}} {
				msg.SessionID = "s"
				_, err = db.AppendMessage(ctx, msg)
				must(err)
			}
			group := []SessionAsk{{RequestID: "ask-1", InputID: "input"}, {RequestID: "ask-2", InputID: "input"}}
			must(db.SaveSessionAsks(ctx, "s", group))
			_, err = db.DeleteMessage(ctx, "s", "prior")
			must(err)
			if saved, err := db.SessionAsks(ctx, "s"); err != nil || len(saved) != 2 {
				t.Fatal("unrelated deletion invalidated asks", saved, err)
			}
			switch op {
			case "send":
				_, err = db.AppendMessage(ctx, Message{ID: "next", SessionID: "s", Role: "user"})
			case "regenerate":
				err = db.ResetLastTurn(ctx, "s", 2, 2)
			case "delete":
				_, err = db.DeleteMessage(ctx, "s", "reply")
			case "cancel":
				_, err = db.CancelSessionAsks(ctx, "s")
			case "clear":
				_, err = db.ClearMessages(ctx, "s")
			}
			must(err)
			if err = db.AnswerSessionAsk(ctx, "s", group, group[:1]); err != ErrNotFound {
				t.Fatal("stale snapshot restored", err)
			}
			if saved, err := db.SessionAsks(ctx, "s"); err != nil || len(saved) != 0 {
				t.Fatal(saved, err)
			}
		})
	}
}
