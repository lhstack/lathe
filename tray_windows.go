//go:build windows

// 托盘与窗口生命周期的宿主逻辑。
//
// 这个文件只做三件事，且都只有 Wails 宿主层能决定：
//  1. 托盘存在：左键点击回到窗口，菜单里能「显示主窗口 / 退出」；
//  2. 关闭按钮不退出：拦下关闭，改为隐藏到托盘（用户以为退出、其实还在跑，
//     这是桌面常驻程序的通行做法，也让正在跑的一轮对话不会被误关掉）；
//  3. 真正退出只有一条路：托盘菜单的「退出」。
//
// 一个必须守住的约束：退出必须走 Wails 的 Quit，而不是 os.Exit。
// os.Exit 会跳过 OnShutdown，那里的 store.Close 一旦被跳过，
// SQLite 的 WAL 可能留下未合并的帧，下次启动就会读到半截历史。

package main

import (
	"context"
	"os"
	goruntime "runtime"
	"sync"

	"lathe/internal/events"

	"fyne.io/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// tray 负责托盘图标与菜单，并把点击事件送回主窗口。
type tray struct {
	// ctx 是 Wails 启动时给的上下文，所有 runtime 调用都要它。
	ctx context.Context

	mu sync.Mutex
	// quitting 标记「已经在真正退出」，用来区分「关窗口」与「点退出」。
	// 没有它的话，托盘的退出会先被 OnBeforeClose 拦成隐藏，进程永远退不掉。
	quitting bool
	// started 确保托盘只初始化一次；Wails 的 OnStartup 在某些路径上可能重入。
	started bool
}

// attach 记录上下文，供托盘回调使用。
func (t *tray) attach(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ctx = ctx
}

// context 安全地取出当前上下文。
func (t *tray) context() context.Context {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ctx
}

// beginQuit 标记即将真正退出，让 OnBeforeClose 放行。
func (t *tray) beginQuit() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.quitting = true
}

// isQuitting 报告是否已进入退出流程。
func (t *tray) isQuitting() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.quitting
}

// start 启动托盘。
//
// 必须在 goroutine 里跑：systray.Run 会阻塞在自己的消息循环上，
// 放在 OnStartup 里同步调用会让 Wails 的主循环永远起不来。
//
// 那个 goroutine 还必须 LockOSThread：systray 在它内部创建一个 Win32 窗口，
// 而窗口的消息队列属于创建它的 OS 线程。goroutine 一旦被调度到另一个线程，
// GetMessage 就在没有该窗口队列的线程上阻塞，托盘图标看似正常却点不开菜单——
// 表现正是「右键没菜单、只能任务管理器杀进程」，而且是时好时坏的。
// systray 包 init() 里的 LockOSThread 锁的是导入它的那个 goroutine（主线程），
// 不影响这个新 goroutine，所以必须在这里自己锁。
func (t *tray) start() {
	t.mu.Lock()
	if t.started {
		t.mu.Unlock()
		return
	}
	t.started = true
	t.mu.Unlock()

	go func() {
		goruntime.LockOSThread()
		// 不 Unlock：托盘消息循环活到进程结束，线程必须一直是同一个。
		systray.Run(t.onReady, t.onExit)
	}()
}

// onReady 在托盘就绪后装配图标与菜单。
func (t *tray) onReady() {
	systray.SetIcon(appIconBytes)
	systray.SetTooltip(appDisplayName)

	show := systray.AddMenuItem("显示主窗口", "把 Lathe 窗口调回前台")
	systray.AddSeparator()
	quit := systray.AddMenuItem("退出", "退出 Lathe")

	// 左键直接回窗口：这是托盘程序最常用的动作，不该先进菜单再点一次。
	systray.SetOnTapped(func() { t.showWindow() })

	// 右键交给 systray 自己弹菜单（不设 SetOnSecondaryTapped）。
	go func() {
		for {
			select {
			case _, ok := <-show.ClickedCh:
				if !ok {
					return
				}
				t.showWindow()
			case _, ok := <-quit.ClickedCh:
				if !ok {
					return
				}
				t.quit()
				return
			}
		}
	}()
}

// onExit 在托盘退出时收尾；这里不做实际清理，清理在 Wails 的 OnShutdown。
func (t *tray) onExit() {}

// showWindow 把窗口调回前台。
//
// 隐藏过的窗口直接 Show 不会抢焦点，用户会觉得「点了没反应」，
// 因此先 Show 再显式 restore 一次焦点。
func (t *tray) showWindow() {
	ctx := t.context()
	if ctx == nil {
		return
	}
	runtime.WindowShow(ctx)
	runtime.WindowUnminimise(ctx)
}

// hideWindow 隐藏窗口，进程与正在跑的对话继续存活。
func (t *tray) hideWindow() {
	ctx := t.context()
	if ctx == nil {
		return
	}
	// WebView 隐藏时可能先暂停页面，先通知主控释放正在使用的麦克风。
	runtime.EventsEmit(ctx, events.NameControlWindowHidden)
	runtime.WindowHide(ctx)
}

// quit 真正退出：先停托盘，再让 Wails 走完整关闭流程。
func (t *tray) quit() {
	t.beginQuit()
	ctx := t.context()
	if ctx == nil {
		// 没有上下文说明启动没走完，此时只能直接退出。
		os.Exit(0)
		return
	}
	// runtime.Quit 会触发 OnBeforeClose；因为已置 quitting，拦截会放行，
	// 随后走 OnShutdown 关库。
	runtime.Quit(ctx)
}

// shouldHideOnClose 是「点关闭时要不要隐藏」的纯判定。
//
// 判定与副作用分在这一层，是因为 runtime.WindowHide 对一个非 Wails 上下文
// 会直接 log.Fatalf 退出进程：判定必须能单独被测试，不能靠真去调一次来验证。
func (t *tray) shouldHideOnClose() bool {
	return !t.isQuitting()
}

// onBeforeClose 决定「点关闭」时是否阻止真正关闭。
//
// 返回 true 表示阻止默认关闭行为，因此这里改成隐藏。
func (t *tray) onBeforeClose(_ context.Context) bool {
	if !t.shouldHideOnClose() {
		return false
	}
	t.hideWindow()
	return true
}
