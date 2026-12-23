import { expect, test } from '@playwright/test'
import { isSameOrInsidePath } from '../src/lib/movePaths'

test('move destination ancestry is segment-aware for POSIX, drive, UNC and workspace paths', () => {
  const cases: [string, string, boolean][] = [
    ['/Users/me/project', '/Users/me/project/src', true],
    ['/Users/me/project', '/Users/me/project-archive', false],
    ['/Users/me/project', '/Users/me', false],
    ['C:\\Users\\Me\\Project', 'c:/users/me/project/src', true],
    ['C:\\Users\\Me\\Project', 'C:\\Users\\Me\\Project-old', false],
    ['\\\\server\\share\\repo', '//SERVER/SHARE/repo/child', true],
    ['\\\\server\\share', '//SERVER/SHARE/repo', true],
    ['//server/share/repo', '//server/sharerepo/child', false],
    ['/a/src', '/a/src/../target', false],
    ['C:\\folder', 'D:\\folder\\file', false],
    ['docs', 'docs/nested', true],
    ['docs', 'docs-old', false],
    ['src/../docs', 'docs/child', true],
  ]
  for (const [source, destination, expected] of cases) {
    expect(isSameOrInsidePath(source, destination), `${source} → ${destination}`).toBe(expected)
  }
})
