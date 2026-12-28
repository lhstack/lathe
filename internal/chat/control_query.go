package chat

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"lathe/internal/config"
	"lathe/internal/mcps"
	"lathe/internal/shell"
)

const controlListLimit = 24

func (t *controlDispatch) query(ctx context.Context, call controlCall) (any, error) {
	if call.cmd.name == "help" {
		commands := make([]map[string]string, 0, len(call.menu.commands)+2)
		for _, c := range call.menu.all() {
			row := map[string]string{"command": c.name, "description": c.description, "permission": "read_only"}
			if c.action != "" {
				row["permission"] = "user_confirmation"
			}
			if c.target != "" {
				row["ref"] = "optional: " + c.target + " (current turn only)"
			}
			commands = append(commands, row)
		}
		return commands, nil
	}
	s := t.service
	switch call.menu.name {
	case "control", "tasks":
		return t.activity(ctx, call.cmd.name)
	case "chat":
		return t.sessions(ctx, call.cmd.name == "running")
	case "usage":
		return s.UsageTotalsAll(ctx)
	case "settings", "terminal":
		prefs, err := s.Settings(ctx)
		if err != nil {
			return nil, err
		}
		if call.menu.name == "terminal" {
			_, effective, err := shell.ResolveEffective(prefs.CommandShell)
			if err != nil {
				return nil, err
			}
			return map[string]string{"shell": effective.ID}, nil
		}
		return map[string]any{"defaultApproval": prefs.DefaultApproval, "contextTokens": prefs.ContextTokens, "retryMax": prefs.RetryMax, "maxIterations": prefs.MaxIterations}, nil
	case "providers":
		count, err := s.store.CountProviders(ctx)
		if err != nil {
			return nil, err
		}
		models, err := s.store.ListAllModels(ctx)
		if err != nil {
			return nil, err
		}
		audio := 0
		for _, m := range models {
			if slices.Contains(config.SplitCapabilities(m.Capabilities), config.CapabilityAudio) {
				audio++
			}
		}
		return map[string]int{"providers": count, "models": len(models), "declaredAudio": audio}, nil
	case "model_catalog":
		presets, err := s.store.ListModelCapabilityPresets(ctx)
		if err != nil {
			return nil, err
		}
		audio := 0
		for _, p := range presets {
			if slices.Contains(config.SplitCapabilities(p.Capabilities), config.CapabilityAudio) {
				audio++
			}
		}
		return map[string]int{"presets": len(presets), "declaredAudio": audio}, nil
	case "prompts":
		items, err := s.PromptOptions(ctx)
		return map[string]int{"prompts": len(items)}, err
	case "files":
		items, err := s.ListSessions(ctx)
		if err != nil {
			return nil, err
		}
		count := 0
		for _, item := range items {
			if item.WorkDir != "" {
				count++
			}
		}
		return map[string]int{"sessionsWithDirectory": count}, nil
	case "mcp", "skills":
		return s.controlExtensions(ctx, call.menu.name)
	}
	return nil, errControlAction
}

func (t *controlDispatch) activity(ctx context.Context, command string) (any, error) {
	status, err := t.service.ControlStatus(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]any{"approvals": len(status.Approvals), "questions": len(status.Asks)}
	switch command {
	case "pending":
		return counts, nil
	case "status":
		counts["runningSessions"] = status.Running
		counts["queued"] = status.Queued
		counts["tasks"] = len(status.Tasks)
		return counts, nil
	case "list":
		sort.SliceStable(status.Tasks, func(i, j int) bool { return status.Tasks[i].StartedAt > status.Tasks[j].StartedAt })
		rows := []map[string]any{}
		for _, task := range status.Tasks[:min(len(status.Tasks), controlListLimit)] {
			ref := t.reference(task.SessionID, &task)
			rows = append(rows, map[string]any{"ref": ref, "kind": task.Kind, "startedAt": task.StartedAt})
		}
		return map[string]any{"total": len(status.Tasks), "tasks": rows}, nil
	}
	return nil, errControlAction
}

func (t *controlDispatch) sessions(ctx context.Context, runningOnly bool) (any, error) {
	sessions, err := t.service.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	rows := []map[string]any{}
	total := 0
	for _, item := range sessions {
		if runningOnly && !item.Running {
			continue
		}
		total++
		if len(rows) >= controlListLimit {
			continue
		}
		ref := t.reference(item.ID, nil)
		rows = append(rows, map[string]any{"ref": ref, "running": item.Running, "archived": item.Archived, "pinned": item.Pinned})
	}
	return map[string]any{"total": total, "sessions": rows}, nil
}

func (t *controlDispatch) reference(id string, task *ControlTask) string {
	for _, r := range t.reply.References {
		if r.SessionID == id && (r.Task == nil && task == nil || r.Task != nil && task != nil && *r.Task == *task) {
			return r.Ref
		}
	}
	prefix := "S"
	if task != nil {
		prefix = "T"
	}
	ref := fmt.Sprintf("%s%d", prefix, len(t.reply.References)+1)
	t.reply.References = append(t.reply.References, ControlReference{Ref: ref, SessionID: id, Task: task})
	return ref
}

// MCPStatus 会连接外部服务器。这里只读全局配置，不探测、不返回名称、位置、正文或错误细节。
func (s *Service) controlExtensions(ctx context.Context, menu string) (any, error) {
	enabled := 0
	if menu == "mcp" {
		policy, err := s.extensionPolicy(ctx, "")
		if err != nil {
			return nil, err
		}
		inventory, errs := mcps.LoadConfigured(s.cfg.DataDir, "")
		for _, cfg := range mcps.Active(inventory) {
			if policy.server(cfg).Enabled {
				enabled++
			}
		}
		return map[string]int{"configured": len(inventory), "enabled": enabled, "configurationErrors": len(errs)}, nil
	}
	status, err := s.SkillStatus(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, item := range status.Skills {
		if item.Active && item.Enabled {
			enabled++
		}
	}
	return map[string]int{"installed": len(status.Skills), "enabled": enabled, "configurationErrors": len(status.Errors)}, nil
}
