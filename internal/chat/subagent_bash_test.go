package chat

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mockmodel"
	"lathe/internal/provider"
	"lathe/internal/store"
	"lathe/internal/subagent"
)

func TestSubAgentBashLegacyDefinition(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE subagents (
		id TEXT PRIMARY KEY, name TEXT, description TEXT, provider_id TEXT, model_id TEXT,
		instruction TEXT, created_at INTEGER, updated_at INTEGER);
		INSERT INTO subagents VALUES ('old', 'review', 'existing', 'p', 'm', 'keep', 1, 2);
		PRAGMA user_version = 17;`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	def, err := st.GetSubAgent(context.Background(), "old")
	if err != nil || def.AllowBash || def.Instruction != "keep" || def.Name != "review" {
		t.Fatalf("legacy definition: %+v, %v", def, err)
	}
}

func TestSubAgentBashOptIn(t *testing.T) {
	s, st, _, modelID := newTestService(t)
	ctx := context.Background()
	def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "review", ProviderID: "p1", ModelID: modelID})
	if err != nil || def.AllowBash {
		t.Fatalf("default: %+v, %v", def, err)
	}
	for _, allow := range []bool{true, false} {
		def.AllowBash = allow
		saved, err := s.SaveSubAgent(ctx, def)
		if err != nil || saved.AllowBash != allow {
			t.Fatalf("save: %+v, %v", saved, err)
		}
		list, err := st.ListSubAgents(ctx)
		if err != nil || len(list) != 1 || list[0].AllowBash != allow {
			t.Fatalf("list: %+v, %v", list, err)
		}
		var bash, read bool
		for _, tool := range subAgentBuiltins(t.TempDir(), "", saved.AllowBash) {
			switch tool.Name {
			case "bash":
				bash = true
				if tool.Policy != agent.PolicyExec {
					t.Fatal("bash must require execution permission")
				}
			case "read":
				read = true
			default:
				if tool.Policy != agent.PolicyRead {
					t.Fatalf("unexpected permission: %s", tool.Name)
				}
			}
		}
		if !read || bash != allow || (s.subAgentApprover("s", saved) != nil) != allow {
			t.Fatalf("allow=%v read=%v bash=%v", allow, read, bash)
		}
	}
}

func TestSubAgentBashApproval(t *testing.T) {
	for _, tc := range []struct{ action, mode, status string }{
		{"allow", config.ApprovalSuggest, events.ToolStatusOK},
		{"deny", config.ApprovalAutoEdit, events.ToolStatusDenied},
		{"cancel", config.ApprovalSuggest, ""},
		{"auto", config.ApprovalFullAuto, events.ToolStatusOK},
	} {
		t.Run(tc.action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s, st, _, _ := newTestService(t)
			bus := newEventBus()
			s.approver = newApprovalRequester(bus, st)
			p, err := st.CreateProvider(ctx, store.Provider{ID: "mock-p", Name: provider.MockProviderName, BaseURL: config.DefaultBaseURL})
			if err != nil {
				t.Fatal(err)
			}
			m, err := st.CreateModel(ctx, store.Model{ID: "mock-m", ProviderID: p.ID, Name: mockmodel.ApprovalName, ContextWindow: config.DefaultContextTokens})
			if err != nil {
				t.Fatal(err)
			}
			def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "runner", ProviderID: p.ID, ModelID: m.ID, AllowBash: true})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			session, err := s.CreateSession(ctx, "", dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionApproval(ctx, session.ID, tc.mode); err != nil {
				t.Fatal(err)
			}
			settings, err := st.LoadSettings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// A previous grant to the parent must not authorize the child.
			s.approver.alwaysAllow[allowKey(session.ID, "bash")] = struct{}{}
			req := subagent.Request{SessionID: session.ID, AgentName: def.Name, Prompt: "run"}
			progress, done := s.subagents.Start(ctx, req, func(runCtx context.Context, progress *subagent.Progress) (string, error) {
				return s.runSubAgent(runCtx, def, dir, "", req.Prompt, settings, progress)
			}, func(events.Subagent) {})
			progress.Show()
			var requestID string
			if tc.action != "auto" {
				approval := bus.waitFor(t, events.NameAgentApproval).(events.Approval)
				requestID = approval.RequestID
				pending := s.PendingInteractions(session.ID).Approvals
				if approval.ToolName != "bash" || approval.SubagentName != def.Name || len(pending) != 1 || pending[0] != approval {
					t.Fatalf("event=%+v pending=%+v", approval, pending)
				}
				if tc.action == "cancel" {
					err = s.subagents.Stop(progress.ID())
				} else {
					err = s.ResolveApproval(ctx, requestID, tc.action == "allow", false, "")
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			select {
			case task := <-done:
				if tc.action == "cancel" {
					if task.Status != subagent.StatusStopped {
						t.Fatalf("cancelled: %+v", task)
					}
				} else {
					view, _ := progress.Snapshot()
					if task.Status != subagent.StatusOK || len(view.Tools) != 1 || view.Tools[0].Status != tc.status {
						t.Fatalf("task=%+v tools=%+v", task, view.Tools)
					}
					if strings.Contains(view.Tools[0].Content, "mock-approved") != (tc.status == events.ToolStatusOK) {
						t.Fatalf("unexpected command result: %+v", view.Tools[0])
					}
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if requestID != "" {
				closed := bus.waitFor(t, events.NameAgentApprovalClosed).(events.ApprovalClosed)
				if closed.SessionID != session.ID || closed.RequestID != requestID {
					t.Fatalf("closed wrong request: %+v", closed)
				}
			} else if _, asked := bus.find(events.NameAgentApproval); asked {
				t.Fatal("full-auto prompted for approval")
			}
			if len(s.PendingInteractions(session.ID).Approvals) != 0 {
				t.Fatal("stale pending approval")
			}
		})
	}
}
