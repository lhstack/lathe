//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import "_cgo_export.h"

// NSStatusBar 和按钮的 target 都不能替我们持有整个托盘，故随应用保留一个实例。
@interface LatheTray : NSObject
@property(nonatomic) uintptr_t handle;
@property(nonatomic, retain) NSStatusItem *item;
@property(nonatomic, retain) NSMenu *menu;
@end

@implementation LatheTray
- (void)showWindow:(id)sender {
    latheTrayShow(self.handle);
}

- (void)quit:(id)sender {
    latheTrayQuit(self.handle);
}

- (void)clicked:(NSStatusBarButton *)button {
    NSEvent *event = NSApp.currentEvent;
    if (event.type == NSEventTypeRightMouseUp || (event.modifierFlags & NSEventModifierFlagControl)) {
        // 不给 statusItem 绑定常驻 menu，否则左键也会被菜单截获。
        [self.menu popUpMenuPositioningItem:nil atLocation:NSMakePoint(0, NSMaxY(button.bounds)) inView:button];
        return;
    }
    [self showWindow:button];
}

- (void)install {
    self.item = [NSStatusBar.systemStatusBar statusItemWithLength:NSSquareStatusItemLength];
    NSStatusBarButton *button = self.item.button;
    NSImage *icon = [NSApp.applicationIconImage copy];
    if (!button || !icon) {
        if (self.item) [NSStatusBar.systemStatusBar removeStatusItem:self.item];
        NSAlert *alert = [NSAlert new];
        alert.messageText = @"无法创建 Lathe 菜单栏图标";
        alert.informativeText = @"关闭窗口后，可点击 Dock 中的 Lathe 图标恢复窗口，或右键选择退出。";
        [alert runModal];
        [alert release];
        [icon release];
        return;
    }
    icon.size = NSMakeSize(18, 18);
    button.image = icon;
    [icon release];
    button.toolTip = @"Lathe";
    self.menu = [[[NSMenu alloc] initWithTitle:@"Lathe"] autorelease];
    [self.menu addItemWithTitle:@"显示主窗口" action:@selector(showWindow:) keyEquivalent:@""].target = self;
    [self.menu addItem:NSMenuItem.separatorItem];
    [self.menu addItemWithTitle:@"退出" action:@selector(quit:) keyEquivalent:@""].target = self;
    button.target = self;
    button.action = @selector(clicked:);
    [button sendActionOn:NSEventMaskLeftMouseUp | NSEventMaskRightMouseUp];
}
@end

void latheSetWindowAppearance(int dark) {
    dispatch_async(dispatch_get_main_queue(), ^{
        NSAppearanceName name = dark ? NSAppearanceNameDarkAqua : NSAppearanceNameAqua;
        NSAppearance *appearance = [NSAppearance appearanceNamed:name];
        NSApp.appearance = appearance;

        // mainWindow may be temporarily nil while Wails is activating or showing
        // the webview; fall back to the active/visible app window instead.
        NSWindow *window = NSApp.mainWindow ?: NSApp.keyWindow;
        if (!window) {
            for (NSWindow *candidate in NSApp.windows) {
                if (!window) window = candidate;
                if (candidate.isVisible) {
                    window = candidate;
                    break;
                }
            }
        }
        if (window) {
            window.appearance = appearance;
            NSView *contentView = window.contentView;
            if (contentView) {
                contentView.appearance = appearance;
                [contentView setNeedsDisplay:YES];
            }
            [window displayIfNeeded];
        }
    });
}

// Wails 在后台协程调用 OnStartup，AppKit 操作只能投递到已有的主循环。
void latheInstallTray(uintptr_t handle) {
    dispatch_async(dispatch_get_main_queue(), ^{
        static LatheTray *tray;
        tray = [LatheTray new];
        tray.handle = handle;
        [tray install];
    });
}
