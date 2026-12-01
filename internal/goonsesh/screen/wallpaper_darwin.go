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

// Whether a wallpaper store entry (a dict with Desktop → Content → Choices) shows a picture whose
// file URL starts with one of the prefixes.
static BOOL gsEntryShows(id entry, NSArray<NSString *> *prefixes) {
	if (![entry isKindOfClass:NSDictionary.class]) return NO;
	id choices = entry[@"Desktop"][@"Content"][@"Choices"];
	if (![choices isKindOfClass:NSArray.class]) return NO;
	for (id choice in (NSArray *)choices) {
		if (![choice isKindOfClass:NSDictionary.class]) continue;
		id config = ((NSDictionary *)choice)[@"Configuration"];
		if (![config isKindOfClass:NSData.class]) continue;
		id inner = [NSPropertyListSerialization propertyListWithData:config options:0 format:NULL error:NULL];
		NSString *text = inner ? [inner description] : [[NSString alloc] initWithData:config encoding:NSASCIIStringEncoding];
		for (NSString *prefix in prefixes) {
			if (text && [text containsString:prefix]) return YES;
		}
	}
	return NO;
}

// Takes every entry of the wallpaper store out that still shows a picture from dir: a Space's
// default, a Space's display, a display, or the all-Spaces default. macOS then shows what the
// member chose for everything else. Returns how many were taken out, -1 when the store could not
// be read or written.
static int gsScrubWallpaperStore(const char *storePath, const char *dirPath) {
	@autoreleasepool {
		NSString *store = [NSString stringWithUTF8String:storePath];
		NSString *dir = [NSString stringWithUTF8String:dirPath];
		NSData *data = [NSData dataWithContentsOfFile:store];
		if (data == nil) return -1;
		NSPropertyListFormat format = NSPropertyListBinaryFormat_v1_0;
		NSMutableDictionary *root = [NSPropertyListSerialization propertyListWithData:data
			options:NSPropertyListMutableContainersAndLeaves format:&format error:NULL];
		if (![root isKindOfClass:NSMutableDictionary.class]) return -1;
		NSString *url = [[NSURL fileURLWithPath:dir isDirectory:YES] absoluteString];
		NSArray<NSString *> *prefixes = @[url, dir, [url stringByRemovingPercentEncoding] ?: url];
		int removed = 0;
		NSMutableDictionary *(^dict)(id) = ^NSMutableDictionary *(id value) {
			return [value isKindOfClass:NSMutableDictionary.class] ? value : nil;
		};
		// Displays and Spaces: take the entries out; the Space or display falls back to the default.
		NSMutableDictionary *displays = dict(root[@"Displays"]);
		for (NSString *key in displays.allKeys) {
			if (gsEntryShows(displays[key], prefixes)) { [displays removeObjectForKey:key]; removed++; }
		}
		NSMutableDictionary *spaces = dict(root[@"Spaces"]);
		for (NSString *spaceKey in spaces.allKeys) {
			NSMutableDictionary *space = dict(spaces[spaceKey]);
			if (space == nil) continue;
			if (gsEntryShows(space[@"Default"], prefixes)) { [space removeObjectForKey:@"Default"]; removed++; }
			NSMutableDictionary *spaceDisplays = dict(space[@"Displays"]);
			for (NSString *key in spaceDisplays.allKeys) {
				if (gsEntryShows(spaceDisplays[key], prefixes)) { [spaceDisplays removeObjectForKey:key]; removed++; }
			}
			if (spaceDisplays != nil && spaceDisplays.count == 0) [space removeObjectForKey:@"Displays"];
			if (space[@"Default"] == nil && space[@"Displays"] == nil) [spaces removeObjectForKey:spaceKey];
		}
		// The defaults for everything: their picture goes, so macOS falls back to its own.
		for (NSString *key in @[@"AllSpacesAndDisplays", @"SystemDefault"]) {
			NSMutableDictionary *entry = dict(root[key]);
			if (gsEntryShows(entry, prefixes)) { [entry removeObjectForKey:@"Desktop"]; removed++; }
		}
		if (removed == 0) return 0;
		NSData *out = [NSPropertyListSerialization dataWithPropertyList:root format:format options:0 error:NULL];
		if (out == nil || ![out writeToFile:store atomically:YES]) return -1;
		return removed;
	}
}

// Puts the picture in every Desktop entry of the wallpaper store: the all-Spaces default, the
// system default, every Space's default and every display of every Space, and every display. The
// screen saver entries (Idle) stay as they are. Returns how many entries now show it, -1 when the
// store could not be read or written.
static int gsSetWallpaperStore(const char *storePath, const char *imagePath) {
	@autoreleasepool {
		NSString *store = [NSString stringWithUTF8String:storePath];
		NSData *data = [NSData dataWithContentsOfFile:store];
		if (data == nil) return -1;
		NSPropertyListFormat format = NSPropertyListBinaryFormat_v1_0;
		NSMutableDictionary *root = [NSPropertyListSerialization propertyListWithData:data
			options:NSPropertyListMutableContainersAndLeaves format:&format error:NULL];
		if (![root isKindOfClass:NSMutableDictionary.class]) return -1;
		NSString *url = [[NSURL fileURLWithPath:[NSString stringWithUTF8String:imagePath]] absoluteString];
		NSData *config = [NSPropertyListSerialization dataWithPropertyList:@{@"type": @"imageFile", @"url": @{@"relative": url}}
			format:NSPropertyListBinaryFormat_v1_0 options:0 error:NULL];
		if (config == nil) return -1;
		NSDate *now = [NSDate date];
		__block int set = 0;
		void (^show)(NSMutableDictionary *) = ^(NSMutableDictionary *entry) {
			if (![entry isKindOfClass:NSMutableDictionary.class]) return;
			NSMutableDictionary *desktop = [entry[@"Desktop"] isKindOfClass:NSMutableDictionary.class] ? entry[@"Desktop"] : [NSMutableDictionary dictionary];
			NSMutableDictionary *content = [desktop[@"Content"] isKindOfClass:NSMutableDictionary.class] ? desktop[@"Content"] : [NSMutableDictionary dictionary];
			content[@"Choices"] = [NSMutableArray arrayWithObject:[NSMutableDictionary dictionaryWithDictionary:@{
				@"Configuration": config, @"Files": [NSMutableArray array], @"Provider": @"com.apple.wallpaper.choice.image"}]];
			if (content[@"Shuffle"] == nil) content[@"Shuffle"] = @"$null";
			desktop[@"Content"] = content;
			desktop[@"LastSet"] = now;
			desktop[@"LastUse"] = now;
			entry[@"Desktop"] = desktop;
			set++;
		};
		NSMutableDictionary *(^dict)(id) = ^NSMutableDictionary *(id value) {
			return [value isKindOfClass:NSMutableDictionary.class] ? value : nil;
		};
		for (NSString *key in @[@"AllSpacesAndDisplays", @"SystemDefault"]) {
			if (dict(root[key])) show(root[key]);
		}
		NSMutableDictionary *displays = dict(root[@"Displays"]);
		for (NSString *key in displays.allKeys) show(displays[key]);
		NSMutableDictionary *spaces = dict(root[@"Spaces"]);
		for (NSString *spaceKey in spaces.allKeys) {
			NSMutableDictionary *space = dict(spaces[spaceKey]);
			if (space == nil) continue;
			if (dict(space[@"Default"])) show(space[@"Default"]);
			NSMutableDictionary *spaceDisplays = dict(space[@"Displays"]);
			for (NSString *key in spaceDisplays.allKeys) show(spaceDisplays[key]);
		}
		NSData *out = [NSPropertyListSerialization dataWithPropertyList:root format:format options:0 error:NULL];
		if (out == nil || ![out writeToFile:store atomically:YES]) return -1;
		return set;
	}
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
	// macOS 14 and later: the store, on every Space and display (see setStore); before: NSWorkspace.
	if store := wallpaperStorePath(); store != "" {
		if _, err := os.Stat(store); err == nil {
			if n, err := setStore(store, path); err == nil && n > 0 {
				_ = exec.Command("/usr/bin/killall", "WallpaperAgent").Run()
				return nil
			}
		}
	}
	return setWallpaperWorkspace(path)
}

// With a Space per display (the default), NSWorkspace writes a picture for a display that is not the
// main one into the wrong Space: the display keeps showing its own picture while NSWorkspace reports
// the new one (measured 2026-12-01, macOS 27, a MacBook with an external screen). The store is
// written directly instead, every Space and display, and WallpaperAgent restarted to show it.
func setStore(store, path string) (int, error) {
	cstore, cpath := C.CString(store), C.CString(path)
	defer C.free(unsafe.Pointer(cstore))
	defer C.free(unsafe.Pointer(cpath))
	n := int(C.gsSetWallpaperStore(cstore, cpath))
	if n < 0 {
		return 0, errors.New("could not write the wallpaper store")
	}
	return n, nil
}

func setWallpaperWorkspace(path string) error {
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

// scrubWallpaper takes every picture from dir out of the wallpaper store, on every Space and display,
// and has the agent read it again. NSWorkspace sets the background of the Space that is open, so the
// photos of earlier minutes stay on the Spaces the member left, and the lock screen shows one of
// them even after the background was given back on the open one (seen 2026-12-01). Returns how
// many entries went.
func scrubWallpaper(dir string) (int, error) {
	store := wallpaperStorePath()
	if store == "" {
		return 0, nil
	}
	if _, err := os.Stat(store); err != nil {
		return 0, nil // before macOS 14 there is no store: NSWorkspace's setting is all there is
	}
	removed, err := scrubStore(store, dir)
	if err != nil {
		return 0, err
	}
	if removed > 0 {
		_ = exec.Command("/usr/bin/killall", "WallpaperAgent").Run()
		time.Sleep(1500 * time.Millisecond)
	}
	return removed, nil
}

// scrubStore takes the entries showing a picture from dir out of the store file at path.
func scrubStore(path, dir string) (int, error) {
	cstore, cdir := C.CString(path), C.CString(dir)
	defer C.free(unsafe.Pointer(cstore))
	defer C.free(unsafe.Pointer(cdir))
	removed := int(C.gsScrubWallpaperStore(cstore, cdir))
	if removed < 0 {
		return 0, errors.New("could not read or write the wallpaper store")
	}
	return removed, nil
}

func wallpaperPath() string {
	cpath := C.gsDesktopImage()
	if cpath == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cpath))
	return C.GoString(cpath)
}
