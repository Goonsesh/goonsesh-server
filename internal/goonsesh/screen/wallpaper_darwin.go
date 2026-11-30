//go:build darwin && cgo

package screen

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit -framework Foundation
#import <AppKit/AppKit.h>
#include <stdlib.h>

// NSWorkspace wants the main thread for this; the desktop app runs AppKit's loop there.
static void gsOnMain(void (^work)(void)) {
	if ([NSThread isMainThread]) {
		work();
	} else {
		dispatch_sync(dispatch_get_main_queue(), work);
	}
}

// Every screen gets the picture, filling it. NULL on success, otherwise the reason (free it).
static char *gsSetDesktopImage(const char *path) {
	__block char *failure = NULL;
	@autoreleasepool {
		NSURL *url = [NSURL fileURLWithPath:[NSString stringWithUTF8String:path]];
		gsOnMain(^{
			NSDictionary *options = @{
				NSWorkspaceDesktopImageScalingKey: @(NSImageScaleProportionallyUpOrDown),
				NSWorkspaceDesktopImageAllowClippingKey: @YES,
			};
			for (NSScreen *screen in [NSScreen screens]) {
				NSError *error = nil;
				if (![[NSWorkspace sharedWorkspace] setDesktopImageURL:url forScreen:screen options:options error:&error]) {
					NSString *why = error.localizedDescription ?: @"could not set the background";
					free(failure);
					failure = strdup(why.UTF8String);
				}
			}
		});
	}
	return failure;
}

// The main screen's picture now (free it), or NULL.
static char *gsDesktopImage(void) {
	__block char *path = NULL;
	@autoreleasepool {
		gsOnMain(^{
			NSScreen *screen = [NSScreen mainScreen] ?: [NSScreen screens].firstObject;
			if (screen == nil) {
				return;
			}
			NSURL *url = [[NSWorkspace sharedWorkspace] desktopImageURLForScreen:screen];
			if (url.isFileURL && url.path.length > 0) {
				path = strdup(url.path.UTF8String);
			}
		});
	}
	return path;
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

func wallpaperSupport() string { return "" }

func setWallpaper(path string) error {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	if failure := C.gsSetDesktopImage(cpath); failure != nil {
		defer C.free(unsafe.Pointer(failure))
		return errors.New(C.GoString(failure))
	}
	return nil
}

func currentWallpaper() map[string]string {
	cpath := C.gsDesktopImage()
	if cpath == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(cpath))
	return map[string]string{"path": C.GoString(cpath)}
}

func restoreWallpaper(values map[string]string) error {
	if values["path"] == "" {
		return nil
	}
	return setWallpaper(values["path"])
}
