//go:build darwin && cgo && !web

package clipboard

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>
#include <stdlib.h>

static int copyFileURL(const char *path) {
    @autoreleasepool {
        @try {
            NSString *name = [NSString stringWithUTF8String:path];
            if (!name) return 0;
            NSURL *url = [NSURL fileURLWithPath:name isDirectory:NO];
            NSPasteboard *board = [NSPasteboard generalPasteboard];
            [board clearContents];
            return [board writeObjects:@[url]];
        } @catch (NSException *exception) {
            return 0;
        }
    }
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

// CopyFile 写入文件 URL，供访达粘贴文件，而不是粘贴路径文字。
func CopyFile(abs string) error {
	path := C.CString(abs)
	defer C.free(unsafe.Pointer(path))
	if C.copyFileURL(path) == 0 {
		return errors.New("无法将附件写入系统剪贴板")
	}
	return nil
}
