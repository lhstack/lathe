-- 应用预设用于新模型导入和推理档位选择，不代表厂商上限，不改写用户的 models。
CREATE TABLE IF NOT EXISTS model_capability_catalog (
    model_id          TEXT NOT NULL PRIMARY KEY COLLATE NOCASE,
    label             TEXT NOT NULL,
    aliases           TEXT NOT NULL DEFAULT '', -- 逗号分隔的匹配用别名
    context_window    INTEGER NOT NULL DEFAULT 252000,
    max_output_tokens INTEGER NOT NULL DEFAULT 32768,
    capabilities      TEXT NOT NULL,
    reasoning_levels  TEXT NOT NULL DEFAULT '', -- 记录支持的档位，不指定默认档
    web_search_protocol TEXT NOT NULL DEFAULT '',
    edited            INTEGER NOT NULL DEFAULT 0,
    deleted           INTEGER NOT NULL DEFAULT 0 -- 保留主键，启动时不重新插入已删除的内置预设
);

INSERT INTO model_capability_catalog (model_id, label, aliases, capabilities, reasoning_levels, web_search_protocol) VALUES
    ('gpt-5.6-sol',            'OpenAI GPT-5.6 Sol', 'gpt-5.6', 'text,image', 'none,low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-5.6-terra',          'OpenAI GPT-5.6 Terra', '', 'text,image', 'none,low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-5.6-luna',           'OpenAI GPT-5.6 Luna', '', 'text,image', 'none,low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6-astra',            'OpenAI GPT-6 Astra', '', 'text,image', 'low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6-sol',              'OpenAI GPT-6 Sol', '', 'text,image', 'none,low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6-luna',             'OpenAI GPT-6 Luna', '', 'text,image', 'none,low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6.1-sol',            'OpenAI GPT-6.1 Sol', '', 'text,image', 'low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6.1-terra',          'OpenAI GPT-6.1 Terra', '', 'text,image', 'none,low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6.2-astra',          'OpenAI GPT-6.2 Astra', '', 'text,image', 'low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6.2-sol',            'OpenAI GPT-6.2 Sol', '', 'text,image', 'low,medium,high,xhigh,max', 'openai-responses'),
    ('gpt-6.3-astra',          'OpenAI GPT-6.3 Astra', '', 'text,image,video,audio', 'low,medium,high,xhigh,max', 'openai-responses'),
    ('claude-opus-4-8',        'Anthropic Claude Opus 4.8', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-opus-5',          'Anthropic Claude Opus 5', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-opus-5-5',        'Anthropic Claude Opus 5.5', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-sonnet-5',        'Anthropic Claude Sonnet 5', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-sonnet-5-5',      'Anthropic Claude Sonnet 5.5', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-haiku-5-5',       'Anthropic Claude Haiku 5.5', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-fable-5',         'Anthropic Claude Fable 5', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-fable-5-1',       'Anthropic Claude Fable 5.1', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('claude-fable-5-2',       'Anthropic Claude Fable 5.2', '', 'text,image', 'low,medium,high,xhigh,max', 'anthropic'),
    ('glm-5.3',                '智谱 GLM-5.3', '', 'text', 'low,high,max', ''),
    ('glm-5.3-flash',          '智谱 GLM-5.3 Flash', '', 'text,image', 'low,high,max', ''),
    ('glm-5.3-flashx',         '智谱 GLM-5.3 FlashX', '', 'text,image', 'low,high,max', ''),
    ('glm-5.3-flashx-legal',   '智谱 GLM-5.3 FlashX Legal', '', 'text,image', 'low,high,max', ''),
    ('glm-5.4',                '智谱 GLM-5.4', '', 'text,image', 'low,high,max', ''),
    ('kimi-k3.1-pro',          '月之暗面 Kimi K3.1 Pro', '', 'text,image', 'low,high,max', ''),
    ('kimi-k3.1-pro-highspeed', '月之暗面 Kimi K3.1 Pro Highspeed', '', 'text,image', 'low,high,max', ''),
    ('deepseek-flash',         '深度求索 DeepSeek V4.1 Flash', 'deepseek-v4.1-flash,deepseek-v4.1', 'text,image', 'low,high,max', ''),
    ('deepseek-v4-pro',        '深度求索 DeepSeek V4 Pro', '', 'text', 'low,high,max', ''),
    ('MiniMax-M3.1-Flash',     '稀宇科技 MiniMax M3.1 Flash', '', 'text,image', 'low,medium,high,xhigh,max', ''),
    ('MiniMax-M4',             '稀宇科技 MiniMax M4', '', 'text,image', 'low,medium,high,xhigh,max', ''),
    ('MiniMax-M4-Highspeed',   '稀宇科技 MiniMax M4 Highspeed', '', 'text,image', 'low,medium,high,xhigh,max', ''),
    ('hy4',                   '腾讯混元 Hy4', '', 'text,image', 'high,no_think', ''),
    ('hy4-flash',             '腾讯混元 Hy4 Flash', '', 'text,image', 'high,no_think', ''),
    ('mimo-v2.6-pro',         '小米 MiMo-V2.6 Pro', '', 'text,image', '', ''),
    ('mimo-v2.6-flash',       '小米 MiMo-V2.6 Flash', '', 'text,image', '', ''),
    ('mimo-v2.6-pro-ultraspeed', '小米 MiMo-V2.6 Pro UltraSpeed', '', 'text,image', '', '')
ON CONFLICT (model_id) DO UPDATE SET
    label = excluded.label,
    aliases = excluded.aliases,
    context_window = excluded.context_window,
    max_output_tokens = excluded.max_output_tokens,
    capabilities = excluded.capabilities,
    reasoning_levels = excluded.reasoning_levels,
    web_search_protocol = excluded.web_search_protocol
WHERE edited = 0
  AND (label, aliases, context_window, max_output_tokens, capabilities, reasoning_levels, web_search_protocol)
   IS NOT (excluded.label, excluded.aliases, excluded.context_window, excluded.max_output_tokens, excluded.capabilities,
           excluded.reasoning_levels, excluded.web_search_protocol);
