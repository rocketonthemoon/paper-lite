// WKWebView page for the native renderer: a borderless window parked off screen holding a WKWebView.
// AppKit and WebKit calls all run on the main queue (the app's run loop, or weft_loop_run's in tests).
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <math.h>
#include "weft_native.h"
#include "_cgo_export.h"

static void done(uintptr_t rid, const void *data, int len, const char *err, void *page) {
  weftNativeDone(rid, (void *)data, len, (char *)err, page);
}

@interface WeftPage : NSObject <WKNavigationDelegate>
@property(strong) NSWindow *window;
@property(strong) WKWebView *view;
@property(assign) uintptr_t navID;
@property(strong) WKNavigation *nav;
@property(assign) BOOL crashed;
@end

@implementation WeftPage
- (void)finish:(WKNavigation *)navigation {
  if (self.navID && navigation == self.nav) {
    uintptr_t rid = self.navID;
    self.navID = 0;
    self.nav = nil;
    done(rid, NULL, 0, NULL, NULL);
  }
}
- (void)webView:(WKWebView *)webView didFinishNavigation:(WKNavigation *)navigation {
  [self finish:navigation];
}
// Like headless Chrome, a page that fails to load is rendered as it is rather than failing the job.
- (void)webView:(WKWebView *)webView didFailNavigation:(WKNavigation *)navigation withError:(NSError *)error {
  [self finish:navigation];
}
- (void)webView:(WKWebView *)webView didFailProvisionalNavigation:(WKNavigation *)navigation withError:(NSError *)error {
  [self finish:navigation];
}
- (void)webViewWebContentProcessDidTerminate:(WKWebView *)webView {
  self.crashed = YES;
  if (self.navID) {
    uintptr_t rid = self.navID;
    self.navID = 0;
    self.nav = nil;
    done(rid, NULL, 0, WEFT_ERR_CRASHED, NULL);
  }
}
- (void)resizeTo:(NSSize)size {
  [self.window setContentSize:size];
  [self.view setFrame:NSMakeRect(0, 0, size.width, size.height)];
}
@end

// Pages are handed to Go as retained pointers and released by weft_page_close.
static WeftPage *pageOf(void *p) { return (__bridge WeftPage *)p; }

static BOOL crashed(WeftPage *p, uintptr_t rid) {
  if (!p.crashed) return NO;
  done(rid, NULL, 0, WEFT_ERR_CRASHED, NULL);
  return YES;
}

void weft_page_new(uintptr_t rid, int width, int height) {
  dispatch_async(dispatch_get_main_queue(), ^{
    WeftPage *p = [WeftPage new];
    WKWebViewConfiguration *cfg = [WKWebViewConfiguration new];
    cfg.websiteDataStore = [WKWebsiteDataStore nonPersistentDataStore]; // nothing a render loads is kept
    NSRect frame = NSMakeRect(0, 0, width, height);
    p.view = [[WKWebView alloc] initWithFrame:frame configuration:cfg];
    p.view.navigationDelegate = p;
    // Keep rendering while the window is hidden off screen (WebKit otherwise pauses occluded views).
    SEL noOcclusion = NSSelectorFromString(@"_setWindowOcclusionDetectionEnabled:");
    if ([p.view respondsToSelector:noOcclusion]) {
      NSMethodSignature *sig = [p.view methodSignatureForSelector:noOcclusion];
      NSInvocation *inv = [NSInvocation invocationWithMethodSignature:sig];
      BOOL no = NO;
      [inv setSelector:noOcclusion];
      [inv setArgument:&no atIndex:2];
      [inv invokeWithTarget:p.view];
    }
    p.window = [[NSWindow alloc] initWithContentRect:NSMakeRect(-30000, -30000, width, height)
                                           styleMask:NSWindowStyleMaskBorderless
                                             backing:NSBackingStoreBuffered
                                               defer:NO];
    p.window.releasedWhenClosed = NO;
    p.window.ignoresMouseEvents = YES;
    p.window.excludedFromWindowsMenu = YES;
    p.window.collectionBehavior = NSWindowCollectionBehaviorTransient | NSWindowCollectionBehaviorIgnoresCycle;
    p.window.contentView = p.view;
    [p.window setFrameOrigin:NSMakePoint(-30000, -30000)];
    [p.window orderBack:nil];
    done(rid, NULL, 0, NULL, (__bridge_retained void *)p);
  });
}

void weft_page_set_size(void *page, uintptr_t rid, int width, int height) {
  WeftPage *p = pageOf(page);
  dispatch_async(dispatch_get_main_queue(), ^{
    if (crashed(p, rid)) return;
    [p resizeTo:NSMakeSize(width, height)];
    done(rid, NULL, 0, NULL, NULL);
  });
}

void weft_page_navigate(void *page, uintptr_t rid, const char *url) {
  WeftPage *p = pageOf(page);
  NSString *u = [NSString stringWithUTF8String:url];
  dispatch_async(dispatch_get_main_queue(), ^{
    if (crashed(p, rid)) return;
    if (p.navID) { // the previous one timed out on the Go side; let it go
      done(p.navID, NULL, 0, NULL, NULL);
      p.navID = 0;
    }
    p.navID = rid;
    p.nav = [p.view loadRequest:[NSURLRequest requestWithURL:[NSURL URLWithString:u]]];
    if (!p.nav) { // nothing to load: done at once
      p.navID = 0;
      done(rid, NULL, 0, NULL, NULL);
    }
  });
}

void weft_page_eval(void *page, uintptr_t rid, const char *body) {
  WeftPage *p = pageOf(page);
  NSString *js = [NSString stringWithUTF8String:body];
  dispatch_async(dispatch_get_main_queue(), ^{
    if (crashed(p, rid)) return;
    if (@available(macOS 11.0, *)) {
      [p.view callAsyncJavaScript:js
                        arguments:@{}
                          inFrame:nil
                   inContentWorld:WKContentWorld.pageWorld
                completionHandler:^(id result, NSError *error) {
                  if (error) {
                    NSString *msg = error.userInfo[@"WKJavaScriptExceptionMessage"] ?: error.localizedDescription;
                    done(rid, NULL, 0, p.crashed ? WEFT_ERR_CRASHED : msg.UTF8String, NULL);
                    return;
                  }
                  NSString *s = [result isKindOfClass:[NSString class]] ? result : @"null";
                  const char *c = s.UTF8String;
                  done(rid, c, (int)strlen(c), NULL, NULL);
                }];
    } else {
      done(rid, NULL, 0, "the built-in renderer needs macOS 11 or later", NULL);
    }
  });
}

void weft_page_capture(void *page, uintptr_t rid, double x, double y, double w, double h, double scale) {
  WeftPage *p = pageOf(page);
  dispatch_async(dispatch_get_main_queue(), ^{
    if (crashed(p, rid)) return;
    CGFloat backing = p.window.backingScaleFactor > 0 ? p.window.backingScaleFactor : 1;
    WKSnapshotConfiguration *cfg = [WKSnapshotConfiguration new];
    cfg.rect = NSMakeRect(x, y, w, h); // WKWebView is flipped: y counts down from the top, like the page
    cfg.snapshotWidth = @(w * scale / backing); // in points; the image has backing-scale pixels
    if (@available(macOS 10.15, *)) cfg.afterScreenUpdates = YES;
    [p.view takeSnapshotWithConfiguration:cfg
                        completionHandler:^(NSImage *image, NSError *error) {
                          if (!image) {
                            const char *msg = error ? error.localizedDescription.UTF8String : "snapshot failed";
                            done(rid, NULL, 0, p.crashed ? WEFT_ERR_CRASHED : msg, NULL);
                            return;
                          }
                          NSInteger pw = MAX(1, (NSInteger)lround(w * scale)), ph = MAX(1, (NSInteger)lround(h * scale));
                          NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithBitmapDataPlanes:NULL
                                                                                          pixelsWide:pw
                                                                                          pixelsHigh:ph
                                                                                       bitsPerSample:8
                                                                                     samplesPerPixel:4
                                                                                            hasAlpha:YES
                                                                                            isPlanar:NO
                                                                                      colorSpaceName:NSDeviceRGBColorSpace
                                                                                         bytesPerRow:0
                                                                                        bitsPerPixel:0];
                          rep.size = NSMakeSize(pw, ph);
                          [NSGraphicsContext saveGraphicsState];
                          [NSGraphicsContext setCurrentContext:[NSGraphicsContext graphicsContextWithBitmapImageRep:rep]];
                          [image drawInRect:NSMakeRect(0, 0, pw, ph) fromRect:NSZeroRect operation:NSCompositingOperationCopy fraction:1.0];
                          [NSGraphicsContext restoreGraphicsState];
                          NSData *png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
                          if (!png) {
                            done(rid, NULL, 0, "PNG encoding failed", NULL);
                            return;
                          }
                          done(rid, png.bytes, (int)png.length, NULL, NULL);
                        }];
  });
}

void weft_page_close(void *page) {
  WeftPage *p = (__bridge_transfer WeftPage *)page;
  dispatch_async(dispatch_get_main_queue(), ^{
    if (p.navID) done(p.navID, NULL, 0, WEFT_ERR_CRASHED, NULL);
    p.navID = 0;
    p.view.navigationDelegate = nil;
    [p.window orderOut:nil];
    [p.window close];
  });
}

int weft_loop_init(void) {
  [NSApplication sharedApplication];
  [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
  return 1;
}

void weft_loop_run(void) { [NSApp run]; }

void weft_loop_quit(void) {
  dispatch_async(dispatch_get_main_queue(), ^{
    [NSApp stop:nil];
    // stop: takes effect after the next event; post one so run returns now.
    NSEvent *e = [NSEvent otherEventWithType:NSEventTypeApplicationDefined location:NSZeroPoint modifierFlags:0 timestamp:0 windowNumber:0 context:nil subtype:0 data1:0 data2:0];
    [NSApp postEvent:e atStart:YES];
  });
}
