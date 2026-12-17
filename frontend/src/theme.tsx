import { createContext, useContext, useLayoutEffect, useMemo, useState, type ReactNode } from 'react'
import { ConfigProvider, App as AntApp, theme as antdTheme } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import { backend } from './api/backend'
import { isWeb } from './api/web'

export type ThemeMode = 'dark' | 'light'
interface ThemeContextValue {
  mode: ThemeMode
  setMode: (mode: ThemeMode) => void
}
const ThemeContext = createContext<ThemeContextValue | null>(null)
const THEME_KEY = 'lathe.theme'

function loadTheme(): ThemeMode {
  try {
    return localStorage.getItem(THEME_KEY) === 'light' ? 'light' : 'dark'
  } catch {
    return 'dark'
  }
}

export function useThemeMode(): ThemeContextValue {
  const value = useContext(ThemeContext)
  if (!value) throw new Error('useThemeMode must be used within ThemeProvider')
  return value
}

export function ThemeProvider({ children }: { children: ReactNode }) {
  const [mode, setMode] = useState<ThemeMode>(loadTheme)
  useLayoutEffect(() => {
    document.documentElement.dataset.theme = mode
    try {
      localStorage.setItem(THEME_KEY, mode)
    } catch {
      // Theme preference is optional; storage failure must not block the UI.
    }
    if (!isWeb && window.go?.main?.App) {
      void backend.setNativeAppearance(mode).catch((error: unknown) => {
        console.error('set native appearance:', error)
      })
    }
  }, [mode])
  const value = useMemo(() => ({ mode, setMode }), [mode])
  const light = mode === 'light'
  return (
    <ThemeContext.Provider value={value}>
      <ConfigProvider
        locale={zhCN}
        theme={{
          algorithm: light ? antdTheme.defaultAlgorithm : antdTheme.darkAlgorithm,
          token: {
            colorPrimary: '#5b8def',
            colorBgBase: light ? '#f5f6f8' : '#0f0f11',
            colorBgContainer: light ? '#ffffff' : '#17171b',
            colorBgElevated: light ? '#ffffff' : '#1e1e23',
            colorBorder: light ? '#d8dbe2' : '#34343c',
            colorText: light ? '#20232a' : '#ececf1',
            colorTextSecondary: light ? '#626977' : '#9b9ba7',
            borderRadius: 8,
            fontFamily:
              "-apple-system, BlinkMacSystemFont, 'Segoe UI', 'Microsoft YaHei', sans-serif",
          },
        }}
      >
        <AntApp>{children}</AntApp>
      </ConfigProvider>
    </ThemeContext.Provider>
  )
}
