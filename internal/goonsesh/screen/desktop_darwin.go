//go:build darwin && cgo

package screen

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit -framework QuartzCore -framework ImageIO -framework Foundation
#import <AppKit/AppKit.h>
#import <QuartzCore/QuartzCore.h>
#import <ImageIO/ImageIO.h>
#include <stdlib.h>
#include <string.h>

// The photos as the Mac's background, drawn by this app (2026-12-01): one borderless window per
// screen just below the desktop icons, on every Space, letting every click through. The real
// background stays the member's: no restart of WallpaperAgent (which showed grey for a moment at
// every change), on each screen (NSWorkspace put the picture of a second screen with its own
// Spaces on the wrong Space), and nothing of it on the lock screen or after the app quits.

static NSMutableDictionary<NSNumber *, NSWindow *> *gsWindows;
static NSArray *gsImages; // CGImageRef per screen, or one shared photo
static id gsScreensObserver;

static void gsOnMainThread(void (^work)(void)) {
	if ([NSThread isMainThread]) work(); else dispatch_sync(dispatch_get_main_queue(), work);
}

static NSWindow *gsMakeWindow(NSScreen *screen) {
	NSWindow *window = [[NSWindow alloc] initWithContentRect:screen.frame
	                                               styleMask:NSWindowStyleMaskBorderless
	                                                 backing:NSBackingStoreBuffered
	                                                   defer:NO];
	window.releasedWhenClosed = NO;
	// Above the background, below the desktop's icons.
	window.level = CGWindowLevelForKey(kCGDesktopIconWindowLevelKey) - 1;
	window.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorStationary |
		NSWindowCollectionBehaviorIgnoresCycle | NSWindowCollectionBehaviorFullScreenNone;
	window.ignoresMouseEvents = YES;
	window.opaque = YES;
	window.hasShadow = NO;
	window.backgroundColor = NSColor.blackColor;
	window.animationBehavior = NSWindowAnimationBehaviorNone;
	window.excludedFromWindowsMenu = YES;
	NSView *view = [[NSView alloc] initWithFrame:NSMakeRect(0, 0, NSWidth(screen.frame), NSHeight(screen.frame))];
	CALayer *layer = [CALayer layer];
	layer.backgroundColor = NSColor.blackColor.CGColor;
	layer.contentsGravity = kCAGravityResizeAspectFill;
	view.layer = layer;
	view.wantsLayer = YES;
	layer.masksToBounds = YES;
	window.contentView = view;
	[window setFrame:screen.frame display:NO];
	return window;
}

// Every screen gets a window (new screens one too, gone ones lose theirs) showing the photo; fade:
// cross-fade from the one before.
static void gsLayout(BOOL fade) {
	if (gsWindows == nil) gsWindows = [NSMutableDictionary dictionary];
	NSMutableSet<NSNumber *> *seen = [NSMutableSet set];
	NSUInteger index = 0;
	for (NSScreen *screen in NSScreen.screens) {
		NSNumber *number = screen.deviceDescription[@"NSScreenNumber"];
		if (number == nil) continue;
		[seen addObject:number];
		NSWindow *window = gsWindows[number];
		if (window == nil) {
			window = gsMakeWindow(screen);
			gsWindows[number] = window;
			fade = YES;
		} else if (!NSEqualRects(window.frame, screen.frame)) {
			[window setFrame:screen.frame display:NO];
		}
		CALayer *layer = window.contentView.layer;
		if (fade) {
			CATransition *transition = [CATransition animation];
			transition.type = kCATransitionFade;
			transition.duration = 1.4;
			transition.timingFunction = [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseInEaseOut];
			[layer addAnimation:transition forKey:@"photo"];
		}
		layer.contentsScale = screen.backingScaleFactor;
		layer.contents = gsImages[index++ % gsImages.count];
		[window orderFrontRegardless];
	}
	for (NSNumber *number in gsWindows.allKeys) {
		if (![seen containsObject:number]) {
			[gsWindows[number] close];
			[gsWindows removeObjectForKey:number];
		}
	}
}

// Shows one shared picture or a picture per screen. NULL on success, else the reason (free it).
static char *gsDesktopShow(const char *paths) {
	__block char *failure = NULL;
	@autoreleasepool {
		NSData *json = [NSData dataWithBytes:paths length:strlen(paths)];
		NSArray *files = [NSJSONSerialization JSONObjectWithData:json options:0 error:NULL];
		if (!files.count) return strdup("no photos");
		NSMutableArray *photos = [NSMutableArray array];
		for (NSString *path in files) {
			NSURL *url = [NSURL fileURLWithPath:path];
			CGImageSourceRef source = CGImageSourceCreateWithURL((__bridge CFURLRef)url, NULL);
			CGImageRef image = source ? CGImageSourceCreateImageAtIndex(source, 0, NULL) : NULL;
			if (source) CFRelease(source);
			if (image == NULL) return strdup("could not read the photo");
			[photos addObject:CFBridgingRelease(image)];
		}
		gsOnMainThread(^{
			if (NSApp == nil) {
				failure = strdup("no app");
				return;
			}
			gsImages = photos;
			if (gsScreensObserver == nil) {
				gsScreensObserver = [NSNotificationCenter.defaultCenter
					addObserverForName:NSApplicationDidChangeScreenParametersNotification
					            object:nil
					             queue:NSOperationQueue.mainQueue
					        usingBlock:^(NSNotification *note) { if (gsImages) gsLayout(NO); }];
			}
			gsLayout(YES);
		});
	}
	return failure;
}

// Takes the windows away: the member's own background shows again, as it always was underneath.
static void gsDesktopHide(void) {
	gsOnMainThread(^{
		for (NSWindow *window in gsWindows.allValues) [window close];
		[gsWindows removeAllObjects];
		gsImages = nil;
		if (gsScreensObserver) {
			[NSNotificationCenter.defaultCenter removeObserver:gsScreensObserver];
			gsScreensObserver = nil;
		}
	});
}

// How many of the windows are on screen now (for the tests and the state).
static int gsDesktopShowing(void) {
	__block int n = 0;
	gsOnMainThread(^{
		for (NSWindow *window in gsWindows.allValues) if (window.visible) n++;
	});
	return n;
}
*/
import "C"

import (
	"encoding/json"
	"errors"
	"unsafe"
)

// showOverlay puts the picture on every screen in this app's own background windows.
func showOverlay(path string) error {
	return setPerScreen([]string{path})
}
func supportsPerScreen() bool { return true }

func setPerScreen(paths []string) error {
	raw, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	cpath := C.CString(string(raw))
	defer C.free(unsafe.Pointer(cpath))
	if failure := C.gsDesktopShow(cpath); failure != nil {
		defer C.free(unsafe.Pointer(failure))
		return errors.New(C.GoString(failure))
	}
	return nil
}

func hideOverlay() { C.gsDesktopHide() }

func overlayShowing() int { return int(C.gsDesktopShowing()) }
