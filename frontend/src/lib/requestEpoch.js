// Request generations prevent stale asynchronous completions from mutating current UI state.
export function createRequestEpoch() {
  let epoch = 0
  return {
    begin() {
      epoch += 1
      return epoch
    },
    current() {
      return epoch
    },
    invalidate() {
      epoch += 1
      return epoch
    },
    isCurrent(requestEpoch) {
      return requestEpoch === epoch
    },
  }
}
