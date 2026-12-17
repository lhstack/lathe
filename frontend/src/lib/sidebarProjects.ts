import type { Session } from '../api/backend'

/** 会话仍用自己的 workDir；侧栏只记目录顺序及用户主动移出的项目。 */
export interface SidebarProjects {
  dirs: string[]
  removed: string[]
}

export function loadProjects(key: string): SidebarProjects {
  const raw = localStorage.getItem(key)
  if (!raw) return { dirs: [], removed: [] }
  const parsed = JSON.parse(raw)
  const paths = (value: unknown): string[] => {
    if (!Array.isArray(value) || !value.every((dir) => typeof dir === 'string' && dir.trim())) {
      throw new Error('项目列表格式不正确')
    }
    return [...new Set<string>(value)]
  }
  return { dirs: paths(parsed?.dirs), removed: paths(parsed?.removed) }
}

/** 兼容旧会话。置顶、归档、筛选以及删除最后一条会话都不移除目录。 */
export function mergeSessions(projects: SidebarProjects, sessions: Session[]): SidebarProjects {
  const known = new Set([...projects.dirs, ...projects.removed])
  const added: string[] = []
  for (const { workDir, useDefaultDir } of sessions) {
    if (useDefaultDir || !workDir || known.has(workDir)) continue
    known.add(workDir)
    added.push(workDir)
  }
  return added.length ? { ...projects, dirs: [...added, ...projects.dirs] } : projects
}

/** 移除目录后，原有对话仍可访问；显式在同一目录新建时恢复分组。 */
export function setProjectVisible(projects: SidebarProjects, dir: string, visible: boolean): SidebarProjects {
  const dirs = projects.dirs.filter((path) => path !== dir)
  const removed = projects.removed.filter((path) => path !== dir)
  if (visible) dirs.unshift(dir)
  else removed.push(dir)
  return { dirs, removed }
}
