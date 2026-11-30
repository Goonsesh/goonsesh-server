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
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unsafe"
)

// Since macOS 14 the background lives in the wallpaper store (one file), per display and per Space,
// with the member's own options (shuffle, dynamic, a fill colour). Setting a picture through
// NSWorkspace turns that store into per-display, per-Space entries, and setting the old picture back
// the same way brings the picture back but not the rest (measured 2026-12-01 on macOS 27). So the
// store itself is kept when this app first changes the background, and put back when it is turned
// off: WallpaperAgent is restarted to read it again, exactly as it was.
func wallpaperStorePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "Application Support", "com.apple.wallpaper", "Store", "Index.plist")
}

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
	values := map[string]string{}
	if cpath := C.gsDesktopImage(); cpath != nil {
		values["path"] = C.GoString(cpath)
		C.free(unsafe.Pointer(cpath))
	}
	if store := wallpaperStorePath(); store != "" {
		if data, err := os.ReadFile(store); err == nil && len(data) > 0 && len(data) < 4<<20 {
			values["store"] = base64.StdEncoding.EncodeToString(data)
		}
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

func restoreWallpaper(values map[string]string) error {
	if raw := values["store"]; raw != "" {
		if data, err := base64.StdEncoding.DecodeString(raw); err == nil {
			if store := wallpaperStorePath(); store != "" {
				if err := WriteFileAtomic(store, data); err == nil {
					// The agent reads the store again when it starts; launchd starts it at once.
					_ = exec.Command("/usr/bin/killall", "WallpaperAgent").Run()
					time.Sleep(1500 * time.Millisecond)
					return nil
				}
			}
		}
	}
	if values["path"] == "" {
		return nil
	}
	return setWallpaper(values["path"])
}

func wallpaperPath() string {
	cpath := C.gsDesktopImage()
	if cpath == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cpath))
	return C.GoString(cpath)
}
