export interface ScheduleTrigger {
  kind: 'once' | 'interval' | 'daily' | 'weekly' | 'monthly' | 'cron'
  at: number
  seconds: number
  time: string
  days: number[]
  cron: string
  timezone: string
  catchUp: boolean
  startAt: number
  endAt: number
}

export interface ScheduleDefinition {
  description: string
  trigger: ScheduleTrigger
  workDir: string
  timeoutSeconds: number
  interpreter: string
  script: string
  env: Record<string, string> | null
  modelId: string
  providerId: string
  reasoning: string
  instruction: string
  requirement: string
  agent: boolean
  tools: string[]
  bashAuthorized: boolean
  maxIterations: number
  webSearch: boolean
  condition: 'never' | 'success' | 'always' | 'failure' | 'nonempty' | 'changed'
  template: string
  targets: { id: string; template: string }[]
  controlModelId: string
}

export interface ScheduledTask {
  id: string
  name: string
  type: 'script' | 'llm'
  enabled: boolean
  revision: number
  nextAt: number
  config: ScheduleDefinition
}
export interface ScheduleSummary extends Omit<ScheduledTask, 'config'> {
  trigger: ScheduleTrigger
  targetCount: number
  bashAuthorized: boolean
  activeRunId: string
  lastStatus: string
}
export interface ScheduleRunSummary {
  id: string
  taskId: string
  source: 'manual' | 'test' | 'timer'
  scheduledAt: number
  startedAt: number
  finishedAt: number
  status: string
  deliveries: number
  failed: number
  pending: number
}
export interface ScheduleRun {
  run: ScheduleRunSummary
  error: string
  snapshot: ScheduledTask
  output: {
    text: string; stderr: string; truncated: boolean; exitCode: number | null
    tools: string[] | null; promptTokens: number; completionTokens: number
  }
  deliveries: { id: string; target: string; status: string; error: string; content: string; updatedAt: number }[]
}
export type SchedulePageData<T> = { total: number; items: T[] }
export type ScheduleOption = { id: string; label: string }
