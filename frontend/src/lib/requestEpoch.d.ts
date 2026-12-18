export interface RequestEpoch {
  begin(): number
  current(): number
  invalidate(): number
  isCurrent(requestEpoch: number): boolean
}

export function createRequestEpoch(): RequestEpoch
