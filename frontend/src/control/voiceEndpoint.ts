export function isVoiceEndpoint(endpoint: string) {
  try {
    const url = new URL(endpoint)
    const loopback = url.protocol === 'http:' && ['127.0.0.1', '[::1]', 'localhost'].includes(url.hostname)
    return (loopback || url.protocol === 'https:') && !url.username && !url.password && !url.search && !url.hash
  } catch { return false }
}
