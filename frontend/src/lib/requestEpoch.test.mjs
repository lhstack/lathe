import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { createRequestEpoch } from './requestEpoch.js'

function deferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

test('stale history completion cannot clear the newer request loading state', async () => {
  const requests = createRequestEpoch()
  let loading = false
  const olderLoad = deferred()
  const newerLoad = deferred()

  const first = requests.begin()
  loading = true
  const finishFirst = olderLoad.promise.finally(() => {
    if (requests.isCurrent(first)) loading = false
  })

  const second = requests.begin()
  loading = true
  const finishSecond = newerLoad.promise.finally(() => {
    if (requests.isCurrent(second)) loading = false
  })

  olderLoad.resolve()
  await finishFirst
  assert.equal(loading, true)
  newerLoad.resolve()
  await finishSecond
  assert.equal(loading, false)
})

test('refresh invalidates an in-flight older-page request and allows retry', async () => {
  const requests = createRequestEpoch()
  let loadingOlder = false
  let requestInFlight = false
  const oldPage = deferred()

  const olderPageRequest = requests.current()
  requestInFlight = true
  loadingOlder = true
  const finishOldPage = oldPage.promise.finally(() => {
    if (requests.isCurrent(olderPageRequest)) {
      requestInFlight = false
      loadingOlder = false
    }
  })

  requests.begin()
  requestInFlight = false
  loadingOlder = false
  oldPage.resolve()
  await finishOldPage
  assert.equal(requestInFlight, false)
  assert.equal(loadingOlder, false)

  const retry = requests.current()
  assert.equal(requests.isCurrent(retry), true)
})

test('ChatPanel guards repeated older-page requests and stale finally handlers', () => {
  const source = readFileSync(new URL('../pages/ChatPanel.tsx', import.meta.url), 'utf8')
  assert.match(source, /loadingOlderRef\.current \|\| beforeSeq <= 0/)
  assert.match(source, /if \(!historyRequestRef\.current\.isCurrent\(request\)\) return false/)
  assert.match(source, /if \(historyRequestRef\.current\.isCurrent\(request\)\) \{[\s\S]*?loadingOlderRef\.current = false[\s\S]*?setLoadingOlderMessages\(false\)/)
})
