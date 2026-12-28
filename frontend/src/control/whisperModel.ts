// 只允许固定版本的模型数据。推理代码和 WASM 随应用发布，不从下载站加载。
export const repo = 'onnx-community/whisper-tiny'
export const revision = 'ff4177021cc41f7db950912b73ea4fdf7d01d8e7'
export const modelFiles = [
  ['config.json', 2243, '46aeea0a406afbeb563fc8e59ca10609203df4299af6a83f73752fef369efd2d'],
  ['generation_config.json', 3772, 'f5c67e5a4f7102f8cb4d058bc95da276bbc19eeec997267c3bb0f25ef68facd1'],
  ['preprocessor_config.json', 339, 'a6a76d28c93edb273669eb9e0b0636a2bddbb1272c3261e47b7ca6dfdbac1b8d'],
  ['tokenizer.json', 2480466, '27fc476bfe7f17299480be2273fc0608e4d5a99aba2ab5dec5374b4482d1a566'],
  ['tokenizer_config.json', 282683, '2a4c4281cf9f51ac6ccc406fdc711a087afe6530f671fa7b80953edc498275ce'],
  ['onnx/encoder_model_quantized.onnx', 10124990, '2af4a414ca47aa30f61246017e5fe82b0a8d229281d1255ba666a2a7f6b84d19'],
  ['onnx/decoder_model_merged_quantized.onnx', 30719241, '25e807a962b6349356d0ea5d0dfe530b7e5bf0e2a484aeca0359d03143faddd3'],
] as const
export type ModelFiles = Record<string, ArrayBuffer>
export type DownloadSource = 'huggingface.co' | 'hf-mirror.com'
export const modelSize = modelFiles.reduce((n, [, size]) => n + size, 0)

export async function verified(data: ArrayBuffer, size: number, sha: string) {
  if (!(data instanceof ArrayBuffer) || data.byteLength !== size) return false
  const hash = await crypto.subtle.digest('SHA-256', data)
  return Array.from(new Uint8Array(hash), b => b.toString(16).padStart(2, '0')).join('') === sha
}

// 整个版本对应一条记录，只有 7 个文件全部通过校验才写入。取消不产生半份安装。
async function cache<T>(mode: IDBTransactionMode, operation: (store: IDBObjectStore) => IDBRequest<T>, signal?: AbortSignal) {
  const db = await new Promise<IDBDatabase>((resolve, reject) => {
    const open = indexedDB.open('lathe.control.whisper', 1)
    open.onupgradeneeded = () => open.result.createObjectStore('models')
    open.onerror = () => reject(open.error)
    open.onsuccess = () => resolve(open.result)
  })
  try {
    signal?.throwIfAborted()
    return await new Promise<T>((resolve, reject) => {
      const tx = db.transaction('models', mode)
      const req = operation(tx.objectStore('models'))
      const abort = () => tx.abort()
      signal?.addEventListener('abort', abort, { once: true })
      tx.onabort = () => { signal?.removeEventListener('abort', abort); reject(tx.error ?? signal?.reason) }
      tx.oncomplete = () => { signal?.removeEventListener('abort', abort); resolve(req.result) }
    })
  } finally { db.close() }
}

export const installed = () => cache('readonly', store => store.count(revision))
export const loadModel = (): Promise<ModelFiles | undefined> => cache('readonly', store => store.get(revision))
export const saveModel = (files: ModelFiles, signal: AbortSignal) => cache('readwrite', store => store.put(files, revision), signal)
export const removeModel = () => cache('readwrite', store => store.delete(revision))
