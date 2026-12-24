type Schema = Record<string, unknown>

/** 只在打开调试窗口时生成示例。没有声明入参时返回 null，不展示空编辑器。 */
export function mcpInputExample(schema?: Schema): string | null {
  if (!schema) return null
  // 限制递归引用及重复展开同一定义的开销；示例不是完整的 Schema 校验器。
  let remaining = 512
  const sample = (node: unknown, depth: number): unknown => {
    if (--remaining < 0 || depth > 12) return null
    if (!isObject(node)) return ''
    const preset = explicitSample(node)
    // 有些服务给整个对象标了 default: {}，仍需按属性生成可编辑的示例。
    if (preset !== undefined && (depth > 0 || (isObject(preset) && Object.keys(preset).length))) return preset

    const ref = localRef(schema, node.$ref)
    if (ref) return sample(ref, depth + 1)
    const choices = node.oneOf ?? node.anyOf
    if (Array.isArray(choices)) {
      const choice = choices.find(item => isObject(item) && item.type !== 'null')
      if (choice) return sample(choice, depth + 1)
    }

    const type = Array.isArray(node.type) ? node.type.find(t => t !== 'null') : node.type
    if (type === 'object' || isObject(node.properties) || Array.isArray(node.allOf) || Array.isArray(node.required)) {
      const object: Schema = Object.create(null)
      if (Array.isArray(node.allOf)) {
        for (const part of node.allOf) {
          if (remaining <= 0) break
          const value = sample(part, depth + 1)
          if (isObject(value)) Object.assign(object, value)
        }
      }
      if (isObject(node.properties)) {
        for (const [name, field] of Object.entries(node.properties)) {
          if (remaining <= 0) break
          object[name] = sample(field, depth + 1)
        }
      }
      if (Array.isArray(node.required)) {
        for (const name of node.required) {
          if (typeof name === 'string' && !(name in object)) object[name] = ''
        }
      }
      return object
    }
    if (type === 'array' || node.items) return node.items ? [sample(node.items, depth + 1)] : []
    if (type === 'integer' || type === 'number') {
      if (typeof node.minimum === 'number') return node.minimum
      if (typeof node.maximum === 'number') return Math.min(0, node.maximum)
      return 0
    }
    if (type === 'boolean') return false
    if (type === 'null') return null
    return 'string'
  }

  const example = sample(schema, 0)
  if (isObject(example) && Object.keys(example).length) return JSON.stringify(example, null, 2)
  // 显式接受任意键的字典也需要一个可编辑的入口。
  if (schema.additionalProperties === true || isObject(schema.additionalProperties) || isObject(schema.patternProperties)) return '{}'
  return null
}

function isObject(value: unknown): value is Schema {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function explicitSample(node: Schema): unknown {
  if (Array.isArray(node.examples) && node.examples.length) return node.examples[0]
  for (const key of ['example', 'const', 'default']) {
    if (key in node) return node[key]
  }
  if (Array.isArray(node.enum)) return node.enum[0]
}

/** 仅解析本地 JSON Pointer，不为远程 $ref 发起请求。 */
function localRef(root: Schema, ref: unknown): Schema | undefined {
  if (typeof ref !== 'string' || !ref.startsWith('#/')) return
  let value: unknown = root
  for (const part of ref.slice(2).split('/')) {
    const key = part.replace(/~1/g, '/').replace(/~0/g, '~')
    if (!isObject(value) || !Object.prototype.hasOwnProperty.call(value, key)) return
    value = value[key]
  }
  if (isObject(value)) return value
}
