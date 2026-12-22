import type { ModelCapabilityPreset, NativeTool, NativeToolMap, NativeToolRule, ProviderModel } from '../api/backend'
import { parseCapabilities } from '../components/labels'

// 只有旧版模型视图缺少支持列表；此时只认原先的联网搜索，不推断新权限。
export function modelTools(model?: ProviderModel): NativeTool[] {
  return model ? model.supportedNativeTools ?? ['web_search'] : []
}

export function supportedCapabilities(values: string[], supported: NativeTool[]) {
  return values.filter(item => item !== 'web_search' && item !== 'read_url' || supported.includes(item))
}

export function modelCapabilities(model: ProviderModel) {
  return supportedCapabilities(parseCapabilities(model.capabilities), modelTools(model))
}

export function presetTools(preset: ModelCapabilityPreset): NativeToolMap {
  return preset.nativeTools ?? (preset.webSearchProtocol ? { [preset.webSearchProtocol]: ['web_search'] } : {})
}

// 与后端按规则顺序匹配，官方端点不套用网关的自定义 ID 规则。多选只取交集。
export function matchingTools(rules: NativeToolRule[], protocol: string, names: string[], gateway: boolean) {
  const forName = (name: string) => rules.find(rule => rule.protocol === protocol && (!rule.gatewayOnly || gateway) &&
    (!rule.models?.length || rule.models.includes(name.trim())))?.tools ?? []
  return forName(names[0] ?? '').filter(tool => names.every(name => forName(name).includes(tool)))
}
