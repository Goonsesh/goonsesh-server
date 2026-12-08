// The Goonsesh screen saver (Goonsesh.saver): shows the photos Goonsesh Server keeps ready, full
// screen, one after another.
//
// The server does all the choosing and sizing. It keeps a folder (see GSSaverFolder) with
//   photos/*.jpg     ready-made JPEGs, written as a temp file and renamed; a few are replaced every
//                    few minutes while the saver runs
//   settings.json    {"everySeconds": 60, "version": 1, "order": "shuffle" | "sequence"}
// and this only shows what is in it: shuffled, one photo every everySeconds, covering the screen,
// crossfading. Nothing there: black, with one grey line. "sequence" (galleries in order): by file
// name instead, oldest first, each after the one shown last; the server adds the next photos of the
// gallery at the saver's pace while it runs and takes the shown ones away.
//
// Built by build.sh with plain clang (ARC, no Xcode project). Every screen (and the small preview
// in System Settings) gets its own view instance; they pick their photos independently.

#import <ScreenSaver/ScreenSaver.h>
#import <QuartzCore/QuartzCore.h>
#import <ImageIO/ImageIO.h>
#include <math.h>
#include <pwd.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

// Member-facing. House rule: no dashes of any kind in it.
static NSString *const GSEmptyText = @"No photos yet. Open Goonsesh Server to choose them.";

static const NSTimeInterval GSDefaultEvery = 8;       // settings.json missing or unreadable
static const NSTimeInterval GSMinEvery = 3;
static const NSTimeInterval GSMaxEvery = 3600;
static const NSTimeInterval GSFadeSeconds = 1.6;      // the cross-fade between two photos
static const CGFloat GSZoom = 1.12;                   // how far a photo drifts in (or out) while shown
static const NSTimeInterval GSFrameSeconds = 0.25;    // how often animateOneFrame looks at the clock
static const NSTimeInterval GSEmptyRetrySeconds = 3;  // an empty folder is looked at again this often
static const int GSLoadAttempts = 5;                  // vanished or undecodable files skipped in a row

#pragma mark - The folder

// The folder Goonsesh Server writes. The saver runs inside Apple's sandboxed
// legacyScreenSaver.appex, whose NSHomeDirectory() is its own container, so the REAL home comes from
// the user database. The host is entitled to read any absolute path, so reading it works.
// GOONSESH_SAVER_DIR replaces the folder (tests only).
static NSString *GSSaverFolder(void) {
  NSFileManager *fm = NSFileManager.defaultManager;
  const char *override = getenv("GOONSESH_SAVER_DIR");
  if (override && *override) {
    return [fm stringWithFileSystemRepresentation:override length:strlen(override)];
  }
  NSString *home = nil;
  struct passwd *pw = getpwuid(getuid());
  if (pw && pw->pw_dir && *pw->pw_dir) {
    home = [fm stringWithFileSystemRepresentation:pw->pw_dir length:strlen(pw->pw_dir)];
  }
  if (!home) home = NSHomeDirectory();
  return [home stringByAppendingPathComponent:@"Library/Application Support/Goonsesh Server/screensaver"];
}

static NSArray *GSShuffled(NSArray *items) {
  NSMutableArray *out = [items mutableCopy];
  for (NSUInteger i = out.count; i > 1; i--) {
    [out exchangeObjectAtIndex:i - 1 withObjectAtIndex:arc4random_uniform((uint32_t)i)];
  }
  return out;
}

// Decodes a photo, off the main thread, at no more than the size the view needs to be covered
// (the server sizes them for the main screen; the small preview needs far fewer pixels). The
// result is fully decoded, so putting it on screen costs nothing. NULL when the file is gone or
// is not an image.
static CGImageRef GSCreateImage(NSString *path, CGSize viewPixels) CF_RETURNS_RETAINED;
static CGImageRef GSCreateImage(NSString *path, CGSize viewPixels) {
  NSURL *url = [NSURL fileURLWithPath:path isDirectory:NO];
  NSDictionary *sourceOptions = @{(id)kCGImageSourceShouldCache : @NO};
  CGImageSourceRef source =
      CGImageSourceCreateWithURL((__bridge CFURLRef)url, (__bridge CFDictionaryRef)sourceOptions);
  if (!source) return NULL;
  CGImageRef image = NULL;
  if (CGImageSourceGetCount(source) > 0) {
    NSDictionary *props = CFBridgingRelease(CGImageSourceCopyPropertiesAtIndex(source, 0, NULL));
    double w = [props[(id)kCGImagePropertyPixelWidth] doubleValue];
    double h = [props[(id)kCGImagePropertyPixelHeight] doubleValue];
    int orientation = [props[(id)kCGImagePropertyOrientation] intValue];
    if (orientation >= 5 && orientation <= 8) {  // stored turned by 90 degrees
      double t = w;
      w = h;
      h = t;
    }
    if (w > 0 && h > 0) {
      double longest = MAX(w, h);
      // cover: the image is scaled until BOTH sides reach the view's
      double needed = ceil(longest * MAX(viewPixels.width / w, viewPixels.height / h));
      double maxPixels = (needed >= 1 && needed < longest) ? needed : longest;
      NSDictionary *options = @{
        (id)kCGImageSourceCreateThumbnailFromImageAlways : @YES,
        (id)kCGImageSourceThumbnailMaxPixelSize : @(maxPixels),
        (id)kCGImageSourceCreateThumbnailWithTransform : @YES,
        (id)kCGImageSourceShouldCacheImmediately : @YES,
      };
      image = CGImageSourceCreateThumbnailAtIndex(source, 0, (__bridge CFDictionaryRef)options);
    }
  }
  CFRelease(source);
  return image;
}

#pragma mark - The deck

// Which photo comes next: a shuffled round through everything in photos/, re-listed at every
// change. Files that vanished leave the round; files that arrived join it at a random place; when
// every photo has been shown once, a new shuffled round starts (never with the photo on screen).
// Used on one serial queue only.
@interface GoonseshSaverDeck : NSObject
- (instancetype)initWithFolder:(NSString *)folder;
@property(nonatomic, readonly) NSString *folder;
- (NSArray<NSString *> *)photoPaths;
- (NSString *)nextPathAvoiding:(NSString *)current;  // nil: nothing to show
+ (NSTimeInterval)everySecondsInFolder:(NSString *)folder;
+ (BOOL)sequenceInFolder:(NSString *)folder;
@end

@implementation GoonseshSaverDeck {
  NSMutableArray<NSString *> *_queue;  // still to come in this round
  NSMutableSet<NSString *> *_shown;    // already came in this round
  NSString *_lastName;                 // in sequence: the file name handed out last
}

- (instancetype)initWithFolder:(NSString *)folder {
  if ((self = [super init])) {
    _folder = [folder copy];
    _queue = [NSMutableArray array];
    _shown = [NSMutableSet set];
  }
  return self;
}

// settings.json's everySeconds, clamped to 3...3600; 8 when it is missing or unreadable.
+ (NSTimeInterval)everySecondsInFolder:(NSString *)folder {
  NSData *data = [NSData dataWithContentsOfFile:[folder stringByAppendingPathComponent:@"settings.json"]];
  if (!data) return GSDefaultEvery;
  id json = [NSJSONSerialization JSONObjectWithData:data options:0 error:NULL];
  if (![json isKindOfClass:NSDictionary.class]) return GSDefaultEvery;
  id every = ((NSDictionary *)json)[@"everySeconds"];
  if (![every isKindOfClass:NSNumber.class]) return GSDefaultEvery;
  double seconds = [every doubleValue];
  if (!isfinite(seconds)) return GSDefaultEvery;
  return MIN(GSMaxEvery, MAX(GSMinEvery, seconds));
}

// settings.json's order: "sequence" plays the folder by name (galleries in order).
+ (BOOL)sequenceInFolder:(NSString *)folder {
  NSData *data = [NSData dataWithContentsOfFile:[folder stringByAppendingPathComponent:@"settings.json"]];
  if (!data) return NO;
  id json = [NSJSONSerialization JSONObjectWithData:data options:0 error:NULL];
  if (![json isKindOfClass:NSDictionary.class]) return NO;
  id order = ((NSDictionary *)json)[@"order"];
  return [order isKindOfClass:NSString.class] && [order isEqualToString:@"sequence"];
}

- (NSArray<NSString *> *)photoPaths {
  NSString *dir = [_folder stringByAppendingPathComponent:@"photos"];
  NSArray<NSURL *> *urls = [NSFileManager.defaultManager
        contentsOfDirectoryAtURL:[NSURL fileURLWithPath:dir isDirectory:YES]
      includingPropertiesForKeys:@[ NSURLIsRegularFileKey ]
                         options:0
                           error:NULL];
  NSMutableArray<NSString *> *paths = [NSMutableArray array];
  for (NSURL *url in urls) {
    NSString *name = url.lastPathComponent;
    if ([name hasPrefix:@"."]) continue;  // the server's temp files (and Finder's)
    NSString *ext = name.pathExtension.lowercaseString;
    if (![ext isEqualToString:@"jpg"] && ![ext isEqualToString:@"jpeg"]) continue;
    NSNumber *regular = nil;
    [url getResourceValue:&regular forKey:NSURLIsRegularFileKey error:NULL];
    if (!regular.boolValue) continue;
    [paths addObject:[dir stringByAppendingPathComponent:name]];
  }
  return paths;
}

- (NSString *)nextPathAvoiding:(NSString *)current {
  NSArray<NSString *> *paths = [self photoPaths];
  if ([GoonseshSaverDeck sequenceInFolder:_folder]) {
    // By name: the first after the one handed out last, from the start again at the end.
    if (paths.count == 0) return nil;
    NSArray<NSString *> *sorted = [paths sortedArrayUsingComparator:^NSComparisonResult(NSString *a, NSString *b) {
      return [a.lastPathComponent compare:b.lastPathComponent];
    }];
    NSString *next = sorted.firstObject;
    if (_lastName) {
      for (NSString *path in sorted) {
        if ([path.lastPathComponent compare:_lastName] == NSOrderedDescending) {
          next = path;
          break;
        }
      }
    }
    _lastName = next.lastPathComponent;
    return next;
  }
  NSSet<NSString *> *present = [NSSet setWithArray:paths];
  [_queue filterUsingPredicate:[NSPredicate predicateWithBlock:^BOOL(NSString *path, NSDictionary *bindings) {
            return [present containsObject:path];
          }]];
  [_shown intersectSet:present];
  NSSet<NSString *> *queued = [NSSet setWithArray:_queue];
  for (NSString *path in paths) {
    if ([queued containsObject:path] || [_shown containsObject:path]) continue;
    [_queue insertObject:path atIndex:arc4random_uniform((uint32_t)_queue.count + 1)];
  }
  if (_queue.count == 0) {
    if (paths.count == 0) return nil;
    [_shown removeAllObjects];
    [_queue addObjectsFromArray:GSShuffled(paths)];
    if (_queue.count > 1 && current && [_queue.firstObject isEqualToString:current]) {
      [_queue exchangeObjectAtIndex:0 withObjectAtIndex:1 + arc4random_uniform((uint32_t)_queue.count - 1)];
    }
  }
  NSString *next = _queue.firstObject;
  [_queue removeObjectAtIndex:0];
  [_shown addObject:next];
  return next;
}

@end

#pragma mark - The view

@interface GoonseshSaverView : ScreenSaverView
@end

@implementation GoonseshSaverView {
  NSString *_folder;
  GoonseshSaverDeck *_deck;  // on _loader only
  dispatch_queue_t _loader;  // lists the folder and decodes, off the main thread
  NSView *_photoView;        // hosts the layer the photos are shown in
  NSTextField *_message;     // "No photos yet..."
  // Only two photos are ever held: the one on screen (the layer's contents) and the next one.
  id _nextImage;  // CGImageRef, decoded
  NSString *_nextPath;
  NSString *_currentPath;
  BOOL _loading;
  BOOL _empty;           // the last look at the folder found nothing to show
  BOOL _showingMessage;
  NSUInteger _generation;    // loads started before the last stopAnimation are dropped
  CFTimeInterval _changeAt;  // CACurrentMediaTime() when the photo on screen is due to change
  CFTimeInterval _retryAt;   // when an empty folder is looked at again
  NSTimer *_timer;           // this view's own clock (see startClock)
  CALayer *_shown;           // the layer of the photo on screen
  NSTimeInterval _every;     // how long a photo stays, as settings.json said at its change
}

- (instancetype)initWithFrame:(NSRect)frame isPreview:(BOOL)isPreview {
  self = [super initWithFrame:frame isPreview:isPreview];
  if (!self) return nil;
  _folder = GSSaverFolder();
  _deck = [[GoonseshSaverDeck alloc] initWithFolder:_folder];
  _loader = dispatch_queue_create(
      "com.goonsesh.saver.loader",
      dispatch_queue_attr_make_with_qos_class(DISPATCH_QUEUE_SERIAL, QOS_CLASS_UTILITY, 0));
  [self setAnimationTimeInterval:GSFrameSeconds];
  self.wantsLayer = YES;

  CALayer *photo = [CALayer layer];
  photo.backgroundColor = NSColor.blackColor.CGColor;
  photo.contentsGravity = kCAGravityResizeAspectFill;  // cover: fill the view, centred, crop the rest
  _photoView = [[NSView alloc] initWithFrame:self.bounds];
  _photoView.layer = photo;  // a layer-hosting view: the layer is set BEFORE wantsLayer
  _photoView.wantsLayer = YES;
  _photoView.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
  [self addSubview:_photoView];
  // The crop. Set last: AppKit resets masksToBounds while it adopts the layer (macOS 14 and later
  // views do not clip by default).
  photo.masksToBounds = YES;

  _message = [NSTextField labelWithString:GSEmptyText];
  _message.alignment = NSTextAlignmentCenter;
  _message.textColor = [NSColor colorWithWhite:0.5 alpha:1];
  _message.maximumNumberOfLines = 0;
  _message.cell.wraps = YES;
  _message.cell.scrollable = NO;
  _message.cell.usesSingleLineMode = NO;
  _message.hidden = YES;
  [self addSubview:_message];
  [self layoutMessage];

  if (!isPreview) {
    // macOS 14 and later: legacyScreenSaver (the process that hosts every third-party saver) no
    // longer ends the saver when the screen saver stops. The views keep running and animating in
    // the background, and the next start adds new instances next to the old ones, so they pile up
    // and burn CPU and memory. The common workaround: listen for the system's "will stop" broadcast
    // and end the process ourselves; macOS starts a fresh one the next time. Never in the preview:
    // System Settings keeps its small preview running after a full screen run stops.
    [NSDistributedNotificationCenter.defaultCenter addObserver:self
                                                      selector:@selector(screenSaverWillStop:)
                                                          name:@"com.apple.screensaver.willstop"
                                                        object:nil];
  }
  return self;
}

- (void)dealloc {
  [NSDistributedNotificationCenter.defaultCenter removeObserver:self];
}

- (void)screenSaverWillStop:(NSNotification *)note {
  [self stopAnimation];
  if (@available(macOS 14.0, *)) {
    exit(0);
  }
}

- (BOOL)hasConfigureSheet {
  return NO;
}

- (NSWindow *)configureSheet {
  return nil;
}

- (BOOL)isOpaque {
  return YES;
}

- (void)drawRect:(NSRect)rect {
  [NSColor.blackColor setFill];
  NSRectFill(rect);
}

- (void)setFrameSize:(NSSize)size {
  [super setFrameSize:size];
  [self layoutMessage];
  [CATransaction begin];
  [CATransaction setDisableActions:YES];
  for (CALayer *photo in _photoView.layer.sublayers) photo.bounds = _photoView.layer.bounds;
  [CATransaction commit];
}

// One small grey line, centred; it wraps in the small preview.
- (void)layoutMessage {
  NSRect bounds = self.bounds;
  CGFloat fontSize = round(MIN(14, MAX(9, NSWidth(bounds) / 100)));
  _message.font = [NSFont systemFontOfSize:fontSize];
  CGFloat maxWidth = MAX(40, NSWidth(bounds) - 4 * fontSize);
  NSSize fit = [_message.cell cellSizeForBounds:NSMakeRect(0, 0, maxWidth, CGFLOAT_MAX)];
  fit.width = MIN(maxWidth, ceil(fit.width));
  fit.height = ceil(fit.height);
  _message.frame = NSIntegralRect(NSMakeRect(NSMidX(bounds) - fit.width / 2,
                                             NSMidY(bounds) - fit.height / 2, fit.width, fit.height));
}

- (void)startAnimation {
  [super startAnimation];
  [self startClock];
  [self tick];
}

- (void)stopAnimation {
  [super stopAnimation];
  [_timer invalidate];
  _timer = nil;
  _generation++;
  _loading = NO;
}

// Every screen runs its own clock, as soon as its view is in a window. legacyScreenSaver (macOS 14
// and later) does not reliably start and drive the view of every screen: on a Mac with two screens
// the second one stayed on its first frame, or black (2026-12-01).
- (void)viewDidMoveToWindow {
  [super viewDidMoveToWindow];
  if (self.window) {
    [self startClock];
  } else {
    [_timer invalidate];
    _timer = nil;
  }
}

- (void)startClock {
  if (_timer) return;
  __weak GoonseshSaverView *weakSelf = self;
  _timer = [NSTimer timerWithTimeInterval:GSFrameSeconds repeats:YES block:^(NSTimer *timer) {
    [weakSelf tick];
  }];
  [NSRunLoop.mainRunLoop addTimer:_timer forMode:NSRunLoopCommonModes];
}

- (void)animateOneFrame {
  [self tick];
}

// Runs every frame (GSFrameSeconds); does something only when the photo on screen is due to change.
- (void)tick {
  CFTimeInterval now = CACurrentMediaTime();
  if (now < _changeAt) return;
  if (_nextImage) {
    // The folder is re-read at every change: a photo the server took away since it was prepared
    // is not shown; the next one is prepared instead (and shown as soon as it is ready).
    if (![NSFileManager.defaultManager fileExistsAtPath:_nextPath]) {
      _nextImage = nil;
      _nextPath = nil;
      [self load];
      return;
    }
    _every = [GoonseshSaverDeck everySecondsInFolder:_folder];
    [self showImage:_nextImage path:_nextPath];
    _nextImage = nil;
    _nextPath = nil;
    _changeAt = now + _every;
    [self load];  // the one after it, now, so it is ready in time
    return;
  }
  if (_loading) return;  // still decoding; it goes on screen as soon as it is ready
  if (_empty) {
    [self showMessage];
    if (now < _retryAt) return;
  }
  [self load];
}

- (CGSize)pixelSize {
  CGFloat scale = self.window.backingScaleFactor;
  if (scale <= 0) scale = NSScreen.mainScreen.backingScaleFactor;
  if (scale <= 0) scale = 2;
  // A little larger than the screen: the photo drifts in by GSZoom while it is shown.
  return CGSizeMake(NSWidth(self.bounds) * scale * GSZoom, NSHeight(self.bounds) * scale * GSZoom);
}

// Picks the next photo and decodes it, off the main thread.
- (void)load {
  _loading = YES;
  NSUInteger generation = _generation;
  CGSize pixels = [self pixelSize];
  NSString *avoid = _currentPath;
  GoonseshSaverDeck *deck = _deck;
  __weak GoonseshSaverView *weakSelf = self;
  dispatch_async(_loader, ^{
    NSString *path = nil;
    id image = nil;
    for (int attempt = 0; attempt < GSLoadAttempts && !image; attempt++) {
      path = [deck nextPathAvoiding:avoid];
      if (!path) break;
      CGImageRef decoded = GSCreateImage(path, pixels);
      if (decoded) image = CFBridgingRelease(decoded);
    }
    dispatch_async(dispatch_get_main_queue(), ^{
      [weakSelf loaded:image path:(image ? path : nil) generation:generation];
    });
  });
}

- (void)loaded:(id)image path:(NSString *)path generation:(NSUInteger)generation {
  if (generation != _generation) return;
  _loading = NO;
  if (image) {
    _empty = NO;
    _nextImage = image;
    _nextPath = path;
  } else {
    _empty = YES;
    _retryAt = CACurrentMediaTime() + GSEmptyRetrySeconds;
  }
  if (self.isAnimating) [self tick];
}

// A photo comes in over the one before (a soft cross-fade) and drifts slowly while it is shown: in
// or out, towards a corner picked at random. Two layers at most; the old one goes once the new one
// has faded in.
- (void)showImage:(id)image path:(NSString *)path {
  _currentPath = path;
  _showingMessage = NO;
  _message.hidden = YES;
  CALayer *host = _photoView.layer;
  CALayer *photo = [CALayer layer];
  photo.frame = host.bounds;
  photo.contentsGravity = kCAGravityResizeAspectFill;
  photo.contents = image;

  NSTimeInterval life = MAX(_every, GSMinEvery) + 2 * GSFadeSeconds;
  CGFloat dx = (arc4random_uniform(2) ? 1 : -1) * NSWidth(host.bounds) * 0.025;
  CGFloat dy = (arc4random_uniform(2) ? 1 : -1) * NSHeight(host.bounds) * 0.025;
  CATransform3D wide = CATransform3DIdentity;
  CATransform3D close = CATransform3DTranslate(CATransform3DMakeScale(GSZoom, GSZoom, 1), dx, dy, 0);
  BOOL zoomIn = arc4random_uniform(2) == 0;
  CABasicAnimation *drift = [CABasicAnimation animationWithKeyPath:@"transform"];
  drift.fromValue = [NSValue valueWithCATransform3D:zoomIn ? wide : close];
  drift.toValue = [NSValue valueWithCATransform3D:zoomIn ? close : wide];
  drift.duration = life;
  drift.timingFunction = [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseInEaseOut];
  photo.transform = zoomIn ? close : wide;

  CABasicAnimation *fade = [CABasicAnimation animationWithKeyPath:@"opacity"];
  fade.fromValue = @0;
  fade.toValue = @1;
  fade.duration = GSFadeSeconds;
  fade.timingFunction = [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseInEaseOut];

  [CATransaction begin];
  [CATransaction setDisableActions:YES];
  [host addSublayer:photo];
  [photo addAnimation:drift forKey:@"drift"];
  [photo addAnimation:fade forKey:@"fade"];
  [CATransaction commit];

  CALayer *before = _shown;
  _shown = photo;
  if (before) {
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)((GSFadeSeconds + 0.1) * NSEC_PER_SEC)),
                   dispatch_get_main_queue(), ^{
                     [before removeFromSuperlayer];
                   });
  }
}

- (void)showMessage {
  if (_showingMessage) return;
  _showingMessage = YES;
  _currentPath = nil;
  CALayer *before = _shown;
  _shown = nil;
  [CATransaction begin];
  CABasicAnimation *fade = [CABasicAnimation animationWithKeyPath:@"opacity"];
  fade.fromValue = @1;
  fade.toValue = @0;
  fade.duration = GSFadeSeconds;
  before.opacity = 0;
  [before addAnimation:fade forKey:@"fade"];
  [CATransaction commit];
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)((GSFadeSeconds + 0.1) * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   [before removeFromSuperlayer];
                 });
  _message.hidden = NO;
}

@end
