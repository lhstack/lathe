/** 预览读取前按文件名判型，不能用文本接口试探图片。 */
export function previewKind(path: string) {
  const clean = path.split(/[?#]/)[0].toLowerCase()
  if (/\.(png|jpe?g|gif|webp|bmp|svg|avif|ico)$/.test(clean)) return 'image'
  if (/\.(mp4|webm|mov|mkv|avi|m4v|ogv)$/.test(clean)) return 'video'
  if (/\.(mp3|wav|ogg|m4a|flac|aac|opus|oga|weba)$/.test(clean)) return 'audio'
  if (/\.(xlsx|xls|xlsm|ods)$/.test(clean)) return 'spreadsheet'
  if (/\.(docx|docm|odt)$/.test(clean)) return 'document'
  if (clean.endsWith('.pdf')) return 'pdf'
  return 'text'
}

export function isStreamingMedia(path: string) {
  const kind = previewKind(path)
  return kind === 'audio' || kind === 'video'
}
