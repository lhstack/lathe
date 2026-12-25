import { useEffect, useState, useSyncExternalStore, type SetStateAction } from 'react'
import { App } from 'antd'
import { backend } from '../api/backend'
import { actionError } from '../lib/errors'
import type { AttachmentDraft } from '../types/chat'
import type { AttachmentReads } from './useAttachmentInput'

type Content = { input: string; drafts: AttachmentDraft[] }
type Snapshot = Content & { ready: boolean; failedDraft: Content | null; error: string; missing: string[] }
const openDrafts = new Map<string, ReturnType<typeof createDraft>>()

// Share in-flight writes across remounts, but release large data URLs once a session is idle.
function createDraft(id: string) {
  let state: Snapshot = { input: '', drafts: [], ready: false, failedDraft: null, error: '', missing: [] }
  const reads: AttachmentReads = { pending: 0, onIdle: release }
  const listeners = new Set<() => void>()
  let timer: ReturnType<typeof setTimeout> | undefined
  let revision = '', edits = 0, saved = 0, submitting = 0
  let savedFiles: AttachmentDraft[] = []
  let loading = false, saving = false
  const update = (patch: Partial<Snapshot>) => {
    state = { ...state, ...patch }
    listeners.forEach(notify => notify())
  }
  function release() {
    if (!listeners.size && !reads.pending && !loading && !saving && !submitting && edits === saved && !state.failedDraft && openDrafts.get(id) === draft) openDrafts.delete(id)
  }
  async function load(reload = false) {
    if (loading || saving || submitting || reads.pending || (state.ready && !reload)) return
    const wasReady = state.ready
    loading = true
    update({ ready: false, error: '', missing: [] })
    try {
      const data = await backend.composerDraft(id)
      revision = data.revision
      savedFiles = data.files
      saved = edits
      const missing = data.missingFiles ?? []
      update({ input: data.text, drafts: data.files, ready: !missing.length, missing })
    } catch (err) { update({ ready: wasReady, error: actionError('恢复草稿失败', err) }) }
    finally { loading = false; release() }
  }
  async function flush() {
    clearTimeout(timer)
    if (saving || submitting || !state.ready || edits === saved) return
    const version = edits, { input, drafts } = state
    const replaceFiles = drafts !== savedFiles
    saving = true
    try {
      revision = await backend.saveComposerDraft(id, { text: input, revision, replaceFiles,
        files: replaceFiles ? drafts.map(f => ({ name: f.name, mimeType: f.mimeType, base64Data: f.dataUrl })) : [] })
      saved = version
      savedFiles = drafts
      if (state.error) update({ error: '' })
    } catch (err) { update({ error: actionError('保存草稿失败', err) }) }
    finally {
      saving = false
      if (edits !== version) void flush()
      release()
    }
  }
  function change(patch: Partial<Content>) {
    if (!state.ready) return
    edits++
    update(patch)
    clearTimeout(timer)
    if (patch.drafts || !listeners.size) void flush()
    else timer = setTimeout(flush, 180)
  }
  const draft = {
    get: () => state,
    reads,
    subscribe(notify: () => void) {
      listeners.add(notify)
      openDrafts.set(id, draft)
      void load()
      return () => { listeners.delete(notify); void flush(); release() }
    },
    flush,
    retry: () => state.ready ? flush() : load(),
    reload: () => load(true),
    keepAvailable() {
      if (!state.missing.length || loading) return
      update({ ready: true, missing: [] })
      change({ drafts: [...state.drafts] })
    },
    setInput: (v: SetStateAction<string>) => change({ input: typeof v === 'function' ? v(state.input) : v }),
    setDrafts: (v: SetStateAction<AttachmentDraft[]>) => change({ drafts: typeof v === 'function' ? v(state.drafts) : v }),
    setFailedDraft: (failedDraft: Content | null) => { update({ failedDraft }); release() },
    replace: (input: string, drafts: AttachmentDraft[]) => change({ input, drafts }),
    beginSend() {
      const previous = { input: state.input, drafts: state.drafts }
      const ticket = ++edits
      submitting++
      update({ input: '', drafts: [] })
      return (success: boolean) => {
        submitting--
        if (!success) update(edits === ticket ? previous : { failedDraft: previous })
        void flush()
        release()
      }
    },
  }
  return draft
}

// ChatPanel has a session key. Unmounting it flushes unsaved edits, not a blank draft.
export function useComposerDraft(id: string) {
  const [draft] = useState(() => openDrafts.get(id) ?? createDraft(id))
  const state = useSyncExternalStore(draft.subscribe, draft.get)
  const { message } = App.useApp()
  useEffect(() => {
    if (state.error) message.error(state.error)
  }, [message, state.error])
  useEffect(() => {
    const flush = () => { void draft.flush() }
    window.addEventListener('pagehide', flush)
    document.addEventListener('visibilitychange', flush)
    return () => {
      window.removeEventListener('pagehide', flush)
      document.removeEventListener('visibilitychange', flush)
    }
  }, [draft])
  return { ...draft, ...state }
}
