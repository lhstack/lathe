//go:build windows

package main

import (
	"context"
	"testing"
)

// TestTrayShouldHideOnClose 锁定「点关闭不退出」这一行为。
//
// 这是托盘常驻的唯一正确语义：用户点 X 时进程必须活下来，
// 否则正在跑的一轮对话与后台任务会被无声打断。
//
// 只测判定而不调 onBeforeClose：后者会真的调 runtime.WindowHide，
// 而 Wails 对非其生命周期上下文会 log.Fatalf 直接终止进程，
// 那样测试既跑不完，也验证不了判定本身。
func TestTrayShouldHideOnClose(t *testing.T) {
	var host tray
	host.attach(context.Background())

	if !host.shouldHideOnClose() {
		t.Fatal("未进入退出流程时，关闭窗口必须被拦截（改为隐藏）")
	}
}

// TestTrayShouldHideOnCloseAfterQuit 锁定「托盘退出能真正退掉」。
//
// 少了这个放行，托盘的「退出」会先被拦成隐藏，进程永远退不掉，
// 用户只能去任务管理器杀进程——那会跳过 OnShutdown 的 store.Close，
// SQLite 的 WAL 可能留下未合并的帧，下次启动读到半截历史。
func TestTrayShouldHideOnCloseAfterQuit(t *testing.T) {
	var host tray
	host.attach(context.Background())
	host.beginQuit()

	if host.shouldHideOnClose() {
		t.Fatal("已进入退出流程时，关闭必须放行，否则进程无法退出")
	}
}

// TestTrayContextIsShared 确认托盘回调拿到的是 Wails 给的同一个上下文。
//
// 托盘在 goroutine 里跑，回调可能在 attach 之前或之后触发；
// 这里固定「attach 之后必然可取到」，否则点击托盘会静默无响应。
func TestTrayContextIsShared(t *testing.T) {
	var host tray
	if host.context() != nil {
		t.Fatal("attach 之前不应有上下文")
	}

	type ctxKey string
	ctx := context.WithValue(context.Background(), ctxKey("k"), "v")
	host.attach(ctx)

	got := host.context()
	if got == nil {
		t.Fatal("attach 之后必须能取到上下文")
	}
	if got.Value(ctxKey("k")) != "v" {
		t.Fatal("托盘上下文应原样保留 Wails 传入的值")
	}
}
