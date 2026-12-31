package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/eino-contrib/jsonschema"
	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/generation"
	"lathe/internal/tools"
)

var generationDescriptions = map[string]string{
	generation.ImageTool: "根据文字生成图片", generation.ImageEdit: "编辑图片或根据参考图生成新图",
	generation.SpeechTool: "将用户指定的文字合成为语音", generation.SoundTool: "生成非音乐音效",
	generation.VideoTool: "根据文字或参考图生成视频", generation.VideoEdit: "编辑已有视频",
}

// Only a human-initiated main conversation gets paid tools, never summary,
// debug, sub-agent, polish or automatic task continuations.
func (s *Service) generationTools(ctx context.Context, session, dir string, attachments *turnAttachments) ([]agent.Tool, error) {
	browser := tools.NewBrowser(dir)
	read := func(path string) ([]byte, error) {
		if attachments != nil {
			if item, ok := attachments.AttachmentByPath(path); ok {
				if item.Bytes > 32<<20 {
					return nil, errors.New("参考文件不能超过 32 MiB")
				}
				return attachments.ReadAttachmentBytes(item)
			}
		}
		return browser.ReadGenerationInput(path)
	}
	return s.assembleGeneration(ctx, session, dir, read, nil, func(err error) {
		s.emitter.Emit(events.NameGenerationWarning, events.Error{SessionID: session, Message: err.Error()})
	})
}

func (s *Service) assembleGeneration(ctx context.Context, session, dir string, read, readAbsolute func(string) ([]byte, error), warn func(error)) ([]agent.Tool, error) {
	state, err := s.store.GenerationState(ctx, session, false)
	if err != nil {
		return nil, err
	}
	var result []agent.Tool
	browser := tools.NewBrowser(dir)
	for _, kind := range generation.Kinds {
		p, m, err := resolveGeneration(state, kind)
		if err != nil {
			label := map[string]string{"image": "图片", "audio": "音频", "video": "视频"}[kind]
			warn(fmt.Errorf("%s生成工具未启用：%w", label, err))
			continue
		}
		if m.ID == "" {
			continue
		}
		client := generation.Client{Provider: p, Model: m, Warn: warn, CheckOutput: func() error {
			return browser.CheckGenerationOutput(kind)
		}, Read: read, ReadAbsolute: readAbsolute}
		for _, name := range m.Caps.Tools {
			parameters := m.Parameters(name)
			if client.ReadAbsolute != nil {
				if images, ok := parameters.Properties["images"]; ok {
					images.Items.Description = controlPathHint
				}
				if video, ok := parameters.Properties["video"]; ok {
					video.Description = controlPathHint
					parameters.Properties["video"] = video
				}
				if mask, ok := parameters.Properties["mask"]; ok {
					mask.Description += "。" + controlPathHint
					parameters.Properties["mask"] = mask
				}
			}
			schema, err := json.Marshal(parameters)
			if err != nil {
				return nil, err
			}
			params := new(jsonschema.Schema)
			if err = json.Unmarshal(schema, params); err != nil {
				return nil, fmt.Errorf("生成工具 %s 参数定义无效：%w", name, err)
			}
			result = append(result, agent.Tool{Name: name, Params: params, Policy: agent.PolicyExec,
				ApprovalScope: m.ID + "\x00" + p.BaseURL, ApprovalTarget: fmt.Sprintf("%s · %s · %s", p.Name, m.Name, p.BaseURL),
				Description: generationDescriptions[name] + "。仅在用户明确要求时调用，可能收费并向供应商发送指定素材，结果为工作区相对路径。不要重复提交或自动重试。",
				Run: func(ctx context.Context, raw string) (string, error) {
					// Approval can stay open while another window changes provider settings.
					now, err := s.store.GenerationState(ctx, session, false)
					if err != nil {
						return "", err
					}
					current, model, err := resolveGeneration(now, kind)
					if err != nil {
						return "", err
					}
					if current != p || !reflect.DeepEqual(model, m) {
						return "", errors.New("生成配置已变化，本次未提交，请重新发起")
					}
					files, err := client.Run(ctx, name, raw)
					if err != nil {
						return "", err
					}
					if agent.FinishToolCall(ctx) {
						return "", context.Canceled
					}
					paths, err := browser.SaveGenerated(ctx, files)
					if err != nil {
						return "", fmt.Errorf("供应商已生成，保存文件失败，请勿再次提交：%w", err)
					}
					output, err := json.Marshal(map[string]any{"generated": paths, "kind": kind, "model": m.Name})
					return string(output), err
				},
			})
		}
	}
	return result, nil
}
