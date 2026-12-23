function splitPath(path: string) {
  const windows = /^[a-z]:[\\/]/i.test(path) || /^\\\\/.test(path) || /^\/\//.test(path)
  const slash = path.replace(/\\/g, '/')
  const drive = slash.match(/^([a-z]:)(?:\/|$)/i)
  const unc = !drive && windows && slash.startsWith('//')
  let root = ''
  let rest = slash
  if (drive) {
    root = `${drive[1].toLowerCase()}/`
    rest = slash.slice(drive[0].length)
  } else if (unc) {
    const parts = slash.slice(2).split('/').filter(Boolean)
    if (parts.length >= 2) {
      root = `//${parts[0].toLowerCase()}/${parts[1].toLowerCase()}/`
      rest = parts.slice(2).join('/')
    }
  } else if (slash.startsWith('/')) {
    root = '/'
    rest = slash.slice(1)
  }
  const parts: string[] = []
  for (const part of rest.split('/')) {
    if (!part || part === '.') continue
    if (part === '..') {
      if (parts.length && parts[parts.length - 1] !== '..') parts.pop()
      else if (!root) parts.push(part)
      continue
    }
    parts.push(windows ? part.toLowerCase() : part)
  }
  const joined = parts.join('/')
  if (!root && !joined) return '.'
  return root ? `${root}${joined}` : joined
}

/** Works for POSIX, drive-letter, UNC, and workspace-relative paths. */
export function isSameOrInsidePath(source: string, destination: string) {
  const from = splitPath(source)
  const to = splitPath(destination)
  if (from === to) return true
  return from.endsWith('/') ? to.startsWith(from) : to.startsWith(`${from}/`)
}
