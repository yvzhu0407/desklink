//go:build darwin

#import <Cocoa/Cocoa.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ApplicationServices/ApplicationServices.h>
#import <IOKit/hidsystem/IOLLEvent.h>
#include <math.h>
#include <pthread.h>
#include <stdatomic.h>
#include <time.h>
#include "darwin_kvm.h"

typedef int CGSConnectionID;
extern CGSConnectionID _CGSDefaultConnection(void);
extern CGError CGSSetConnectionProperty(CGSConnectionID cid, CGSConnectionID targetCID, CFStringRef key, CFTypeRef value);

extern void goDarwinLocalMouse(double x, double y, double dx, double dy, int isDrag);
extern void goDarwinRemoteDelta(double dx, double dy);
extern void goDarwinRemoteButton(int btn, int down);
extern void goDarwinRemoteWheel(int dy, int dx);
extern void goDarwinRemoteKey(int keyCode, int down);
extern void goDarwinEscapeRemote(void);
extern void goDarwinHotkeyHandoff(void);

static atomic_int g_remoteActive = 0;
static atomic_int g_tapRunning = 0;
static CFMachPortRef g_eventTap = NULL;
static CFRunLoopRef g_tapLoop = NULL;

static NSMutableArray<NSWindow *> *g_shieldWindows = nil;
static NSCursor *g_emptyCursor = nil;
static atomic_int g_cursorHidden = 0;
static uint64_t g_enterTimeNs = 0;
static uint64_t g_lastRehideNs = 0;

static CGPoint g_parkedCenter = {0, 0};
static double g_warpDeltaX = 0;
static double g_warpDeltaY = 0;
static int g_warpPending = 0;

// Window-drag-to-edge handoff tracking
static int g_leftDragActive = 0;
static CGWindowID g_dragWinID = 0;
static int g_dragWinPID = 0;
static double g_dragWinInitX = 0;
static double g_dragWinInitY = 0;
static double g_dragStartX = 0;
static double g_dragStartY = 0;

static void recordWindowUnderClick(CGPoint pt) {
	g_leftDragActive = 0;
	g_dragWinID = 0;
	g_dragWinPID = 0;

	CFArrayRef list = CGWindowListCopyWindowInfo(
		kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements,
		kCGNullWindowID
	);
	if (list == NULL) return;

	pid_t selfPID = getpid();
	CFIndex count = CFArrayGetCount(list);
	for (CFIndex i = 0; i < count; i++) {
		CFDictionaryRef info = (CFDictionaryRef)CFArrayGetValueAtIndex(list, i);
		CFNumberRef layerNum = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowLayer);
		int layer = -1;
		if (layerNum != NULL) CFNumberGetValue(layerNum, kCFNumberIntType, &layer);
		if (layer != 0) continue;

		CFNumberRef pidNum = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowOwnerPID);
		int ownerPID = 0;
		if (pidNum != NULL) CFNumberGetValue(pidNum, kCFNumberIntType, &ownerPID);
		if (ownerPID <= 0 || ownerPID == (int)selfPID) continue;

		CFDictionaryRef boundsDict = (CFDictionaryRef)CFDictionaryGetValue(info, kCGWindowBounds);
		CGRect bounds;
		if (boundsDict == NULL || !CGRectMakeWithDictionaryRepresentation(boundsDict, &bounds)) continue;
		if (!CGRectContainsPoint(bounds, pt)) continue;

		CFNumberRef winIDNum = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowNumber);
		uint32_t winID = 0;
		if (winIDNum != NULL) CFNumberGetValue(winIDNum, kCFNumberSInt32Type, &winID);

		g_dragWinID = (CGWindowID)winID;
		g_dragWinPID = ownerPID;
		g_dragWinInitX = bounds.origin.x;
		g_dragWinInitY = bounds.origin.y;
		g_dragStartX = pt.x;
		g_dragStartY = pt.y;
		g_leftDragActive = 1;
		break;
	}
	CFRelease(list);
}

int darwinConsumeWindowDragHandoff(double seamX, double seamY) {
	if (!g_leftDragActive || g_dragWinID == 0 || g_dragWinPID <= 0) {
		return 0;
	}

	double curX = g_dragWinInitX;
	double curY = g_dragWinInitY;
	CFArrayRef list = CGWindowListCopyWindowInfo(kCGWindowListOptionIncludingWindow, g_dragWinID);
	if (list != NULL) {
		if (CFArrayGetCount(list) > 0) {
			CFDictionaryRef info = (CFDictionaryRef)CFArrayGetValueAtIndex(list, 0);
			CFDictionaryRef boundsDict = (CFDictionaryRef)CFDictionaryGetValue(info, kCGWindowBounds);
			CGRect bounds;
			if (boundsDict != NULL && CGRectMakeWithDictionaryRepresentation(boundsDict, &bounds)) {
				curX = bounds.origin.x;
				curY = bounds.origin.y;
			}
		}
		CFRelease(list);
	}

	int winMoved = (fabs(curX - g_dragWinInitX) + fabs(curY - g_dragWinInitY)) >= 16.0;
	double relStartY = g_dragStartY - g_dragWinInitY;
	int chromeBarDrag = (relStartY >= 0.0 && relStartY <= 86.0 && hypot(seamX - g_dragStartX, seamY - g_dragStartY) >= 42.0);

	if (!winMoved && !chromeBarDrag) {
		return 0;
	}

	int targetPID = g_dragWinPID;
	g_leftDragActive = 0;
	g_dragWinID = 0;
	g_dragWinPID = 0;

	// Synthesize local LeftMouseUp so macOS drops the window drag cleanly before handoff
	CGEventRef upEv = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseUp, CGPointMake(seamX, seamY), kCGMouseButtonLeft);
	if (upEv != NULL) {
		CGEventPost(kCGHIDEventTap, upEv);
		CFRelease(upEv);
	}
	return targetPID;
}

static uint64_t monotonicNs(void) {
	struct timespec ts;
	clock_gettime(CLOCK_MONOTONIC, &ts);
	return (uint64_t)ts.tv_sec * 1000000000ULL + (uint64_t)ts.tv_nsec;
}

// Allows DeskLink to hide/show the system hardware cursor even while another app is focused in foreground.
static void enableBackgroundCursorControl(void) {
	CFStringRef key = CFStringCreateWithCString(kCFAllocatorDefault, "SetsCursorInBackground", kCFStringEncodingUTF8);
	if (key != NULL) {
		CGSConnectionID cid = _CGSDefaultConnection();
		CGSSetConnectionProperty(cid, cid, key, kCFBooleanTrue);
		CFRelease(key);
	}
}

#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
static void disableQuartzWarpSuppression(void) {
	CGSetLocalEventsSuppressionInterval(0.0);
	CGSetLocalEventsFilterDuringSupressionState(
		kCGEventFilterMaskPermitAllEvents,
		kCGEventSupressionStateSupressionInterval
	);
	CGSetLocalEventsFilterDuringSupressionState(
		kCGEventFilterMaskPermitAllEvents,
		kCGEventSupressionStateRemoteMouseDrag
	);
}
#pragma clang diagnostic pop

static NSCursor *ensureBlankCursor(void) {
	if (g_emptyCursor == nil) {
		NSImage *img = [[NSImage alloc] initWithSize:NSMakeSize(16, 16)];
		[img lockFocus];
		[[NSColor clearColor] set];
		NSRectFill(NSMakeRect(0, 0, 16, 16));
		[img unlockFocus];
		g_emptyCursor = [[NSCursor alloc] initWithImage:img hotSpot:NSMakePoint(8, 8)];
	}
	return g_emptyCursor;
}

@interface DeskLinkShieldView : NSView
@end

@implementation DeskLinkShieldView
- (void)updateTrackingAreas {
	[super updateTrackingAreas];
	for (NSTrackingArea *area in [self trackingAreas]) {
		[self removeTrackingArea:area];
	}
	NSTrackingAreaOptions opts =
		NSTrackingCursorUpdate |
		NSTrackingMouseEnteredAndExited |
		NSTrackingActiveAlways |
		NSTrackingInVisibleRect;
	NSTrackingArea *ta = [[NSTrackingArea alloc] initWithRect:[self bounds] options:opts owner:self userInfo:nil];
	[self addTrackingArea:ta];
}
- (void)cursorUpdate:(NSEvent *)event {
	(void)event;
	[ensureBlankCursor() set];
}
- (void)mouseEntered:(NSEvent *)event {
	(void)event;
	[ensureBlankCursor() set];
}
- (void)resetCursorRects {
	[super resetCursorRects];
	[self addCursorRect:[self bounds] cursor:ensureBlankCursor()];
}
@end

@interface DeskLinkShieldWindow : NSWindow
@end

@implementation DeskLinkShieldWindow
- (BOOL)canBecomeKeyWindow { return NO; }
- (BOOL)canBecomeMainWindow { return NO; }
@end

static void hideShieldWindowsOnMain(void) {
	if (g_shieldWindows != nil) {
		for (NSWindow *w in g_shieldWindows) {
			[w orderOut:nil];
		}
		[g_shieldWindows removeAllObjects];
	}
}

static void showShieldWindowsOnMain(void) {
	if (g_shieldWindows == nil) {
		g_shieldWindows = [[NSMutableArray alloc] init];
	}
	hideShieldWindowsOnMain();
	ensureBlankCursor();

	for (NSScreen *scr in [NSScreen screens]) {
		NSRect frame = [scr frame];
		DeskLinkShieldWindow *w = [[DeskLinkShieldWindow alloc]
			initWithContentRect:frame
			styleMask:NSWindowStyleMaskBorderless
			backing:NSBackingStoreBuffered
			defer:NO];
		[w setReleasedWhenClosed:NO];
		[w setOpaque:NO];
		// Subtle non-zero alpha (1/255) ensures macOS WindowServer hit-tests this shield for cursor updates
		[w setBackgroundColor:[NSColor colorWithCalibratedWhite:0.0 alpha:0.004]];
		[w setAlphaValue:1.0];
		[w setHasShadow:NO];
		[w setIgnoresMouseEvents:NO];
		[w setLevel:kCGMaximumWindowLevel];
		[w setCollectionBehavior:(
			NSWindowCollectionBehaviorCanJoinAllSpaces |
			NSWindowCollectionBehaviorFullScreenAuxiliary |
			NSWindowCollectionBehaviorStationary |
			NSWindowCollectionBehaviorIgnoresCycle
		)];
		DeskLinkShieldView *view = [[DeskLinkShieldView alloc] initWithFrame:NSMakeRect(0, 0, frame.size.width, frame.size.height)];
		[w setContentView:view];
		[w setFrame:frame display:NO];
		[w orderFrontRegardless];
		[w invalidateCursorRectsForView:view];
		[g_shieldWindows addObject:w];
	}
	[ensureBlankCursor() set];
}

static CGPoint mainScreenQuartzCenter(void) {
	CGRect b = CGDisplayBounds(CGMainDisplayID());
	return CGPointMake(CGRectGetMidX(b), CGRectGetMidY(b));
}

static void forceHideHardwareCursor(void) {
	enableBackgroundCursorControl();
	if (atomic_exchange(&g_cursorHidden, 1) == 0) {
		CGDisplayHideCursor(kCGNullDirectDisplay);
	}
}

static void refreshHideHardwareCursor(void) {
	enableBackgroundCursorControl();
	if (atomic_load(&g_cursorHidden)) {
		CGDisplayShowCursor(kCGNullDirectDisplay);
		CGDisplayHideCursor(kCGNullDirectDisplay);
	} else {
		atomic_store(&g_cursorHidden, 1);
		CGDisplayHideCursor(kCGNullDirectDisplay);
	}
}

static void forceShowHardwareCursor(void) {
	enableBackgroundCursorControl();
	if (atomic_exchange(&g_cursorHidden, 0) == 1) {
		CGDisplayShowCursor(kCGNullDirectDisplay);
	}
}

void darwinEnterRemote(void) {
	disableQuartzWarpSuppression();
	enableBackgroundCursorControl();

	CGPoint center = mainScreenQuartzCenter();
	g_parkedCenter = center;

	CGEventRef curEv = CGEventCreate(NULL);
	if (curEv != NULL) {
		CGPoint live = CGEventGetLocation(curEv);
		CFRelease(curEv);
		g_warpDeltaX = round(center.x - live.x);
		g_warpDeltaY = round(center.y - live.y);
		g_warpPending = 12;
	} else {
		g_warpDeltaX = 0;
		g_warpDeltaY = 0;
		g_warpPending = 0;
	}

	atomic_store(&g_remoteActive, 1);
	g_enterTimeNs = monotonicNs();
	forceHideHardwareCursor();
	CGWarpMouseCursorPosition(center);
	CGAssociateMouseAndMouseCursorPosition(false);

	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			if (!atomic_load(&g_remoteActive)) {
				return;
			}
			showShieldWindowsOnMain();
			forceHideHardwareCursor();
		}
	});
}

void darwinLeaveRemote(double hostX, double hostY) {
	disableQuartzWarpSuppression();
	g_warpPending = 0;
	atomic_store(&g_remoteActive, 0);
	CGAssociateMouseAndMouseCursorPosition(true);
	if (hostX >= -10000 && hostY >= -10000) {
		CGWarpMouseCursorPosition(CGPointMake(hostX, hostY));
	}
	forceShowHardwareCursor();

	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			if (atomic_load(&g_remoteActive)) {
				return;
			}
			hideShieldWindowsOnMain();
			forceShowHardwareCursor();
			[[NSCursor arrowCursor] set];
		}
	});
}

static int modifierIsDown(CGKeyCode kc, CGEventFlags flags) {
	switch (kc) {
	case 0x37:
		if (flags & NX_DEVICELCMDKEYMASK) return 1;
		if ((flags & (NX_DEVICELCMDKEYMASK | NX_DEVICERCMDKEYMASK)) == 0 && (flags & kCGEventFlagMaskCommand)) return 1;
		return 0;
	case 0x36:
		return (flags & NX_DEVICERCMDKEYMASK) ? 1 : 0;
	case 0x38:
		if (flags & NX_DEVICELSHIFTKEYMASK) return 1;
		if ((flags & (NX_DEVICELSHIFTKEYMASK | NX_DEVICERSHIFTKEYMASK)) == 0 && (flags & kCGEventFlagMaskShift)) return 1;
		return 0;
	case 0x3C:
		return (flags & NX_DEVICERSHIFTKEYMASK) ? 1 : 0;
	case 0x3A:
		if (flags & NX_DEVICELALTKEYMASK) return 1;
		if ((flags & (NX_DEVICELALTKEYMASK | NX_DEVICERALTKEYMASK)) == 0 && (flags & kCGEventFlagMaskAlternate)) return 1;
		return 0;
	case 0x3D:
		return (flags & NX_DEVICERALTKEYMASK) ? 1 : 0;
	case 0x3B:
		if (flags & NX_DEVICELCTLKEYMASK) return 1;
		if ((flags & (NX_DEVICELCTLKEYMASK | NX_DEVICERCTLKEYMASK)) == 0 && (flags & kCGEventFlagMaskControl)) return 1;
		return 0;
	case 0x3E:
		return (flags & NX_DEVICERCTLKEYMASK) ? 1 : 0;
	default:
		return 0;
	}
}

static CGEventRef deskLinkTapCallback(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *refcon) {
	if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
		if (g_eventTap != NULL) {
			CGEventTapEnable(g_eventTap, true);
		}
		return event;
	}

	int remote = atomic_load(&g_remoteActive);

	if (!remote) {
		if (type == kCGEventLeftMouseDown) {
			recordWindowUnderClick(CGEventGetLocation(event));
			return event;
		}
		if (type == kCGEventLeftMouseUp) {
			g_leftDragActive = 0;
			g_dragWinID = 0;
			return event;
		}
		if (type == kCGEventKeyDown) {
			CGKeyCode kc = (CGKeyCode)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
			CGEventFlags flags = CGEventGetFlags(event);
			// Global Handoff Hotkey on Mac: Ctrl + Option + Cmd + H (0x04) or UpArrow (0x7E)
			if ((kc == 0x04 || kc == 0x7E) &&
				(flags & kCGEventFlagMaskControl) &&
				(flags & kCGEventFlagMaskAlternate) &&
				(flags & kCGEventFlagMaskCommand)) {
				goDarwinHotkeyHandoff();
				return NULL;
			}
			return event;
		}
		if (type == kCGEventMouseMoved ||
			type == kCGEventLeftMouseDragged ||
			type == kCGEventRightMouseDragged ||
			type == kCGEventOtherMouseDragged) {
			CGPoint loc = CGEventGetLocation(event);
			double dx = (double)CGEventGetIntegerValueField(event, kCGMouseEventDeltaX);
			double dy = (double)CGEventGetIntegerValueField(event, kCGMouseEventDeltaY);
			if (dx != 0 || dy != 0) {
				int isDrag = (type == kCGEventLeftMouseDragged && g_leftDragActive) ? 1 : 0;
				goDarwinLocalMouse(loc.x, loc.y, dx, dy, isDrag);
			}
		}
		return event;
	}

	switch (type) {
	case kCGEventMouseMoved:
	case kCGEventLeftMouseDragged:
	case kCGEventRightMouseDragged:
	case kCGEventOtherMouseDragged: {
		double dx = (double)CGEventGetIntegerValueField(event, kCGMouseEventDeltaX);
		double dy = (double)CGEventGetIntegerValueField(event, kCGMouseEventDeltaY);

		if (g_warpPending > 0) {
			double rdx = dx - g_warpDeltaX;
			double rdy = dy - g_warpDeltaY;
			if (fabs(rdx) + fabs(rdy) < fabs(dx) + fabs(dy)) {
				dx = rdx;
				dy = rdy;
				g_warpPending = 0;
			} else {
				g_warpPending--;
			}
		}

		CGPoint loc = CGEventGetLocation(event);
		int repinned = 0;
		if (fabs(loc.x - g_parkedCenter.x) > 1.5 || fabs(loc.y - g_parkedCenter.y) > 1.5) {
			CGWarpMouseCursorPosition(g_parkedCenter);
			CGAssociateMouseAndMouseCursorPosition(false);
			g_warpDeltaX = round(g_parkedCenter.x - loc.x);
			g_warpDeltaY = round(g_parkedCenter.y - loc.y);
			g_warpPending = 12;
			repinned = 1;
		}

		// Compensating re-hide during initial entry or after a Space switch re-pins cursor
		uint64_t now = monotonicNs();
		if ((repinned || (now - g_enterTimeNs < 1200000000ULL)) && (now - g_lastRehideNs > 150000000ULL)) {
			g_lastRehideNs = now;
			refreshHideHardwareCursor();
			dispatch_async(dispatch_get_main_queue(), ^{
				@autoreleasepool {
					if (atomic_load(&g_remoteActive)) {
						[ensureBlankCursor() set];
					}
				}
			});
		}

		if (dx != 0 || dy != 0) {
			goDarwinRemoteDelta(dx, dy);
		}
		return NULL;
	}

	case kCGEventLeftMouseDown:
		goDarwinRemoteButton(1, 1);
		return NULL;
	case kCGEventLeftMouseUp:
		goDarwinRemoteButton(1, 0);
		return NULL;
	case kCGEventRightMouseDown:
		goDarwinRemoteButton(2, 1);
		return NULL;
	case kCGEventRightMouseUp:
		goDarwinRemoteButton(2, 0);
		return NULL;
	case kCGEventOtherMouseDown:
	case kCGEventOtherMouseUp: {
		int down = (type == kCGEventOtherMouseDown) ? 1 : 0;
		int64_t btnNum = CGEventGetIntegerValueField(event, kCGMouseEventButtonNumber);
		int mapped = 3;
		if (btnNum == 3) mapped = 4;
		else if (btnNum == 4) mapped = 5;
		goDarwinRemoteButton(mapped, down);
		return NULL;
	}

	case kCGEventScrollWheel: {
		int64_t cont = CGEventGetIntegerValueField(event, kCGScrollWheelEventIsContinuous);
		int dy = 0, dx = 0;
		if (cont) {
			dy = (int)(CGEventGetIntegerValueField(event, kCGScrollWheelEventPointDeltaAxis1) * 4);
			dx = (int)(-CGEventGetIntegerValueField(event, kCGScrollWheelEventPointDeltaAxis2) * 4);
		} else {
			dy = (int)(CGEventGetIntegerValueField(event, kCGScrollWheelEventDeltaAxis1) * 120);
			dx = (int)(-CGEventGetIntegerValueField(event, kCGScrollWheelEventDeltaAxis2) * 120);
		}
		if (dy != 0 || dx != 0) {
			goDarwinRemoteWheel(dy, dx);
		}
		return NULL;
	}

	case kCGEventKeyDown:
	case kCGEventKeyUp: {
		CGKeyCode kc = (CGKeyCode)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
		CGEventFlags flags = CGEventGetFlags(event);
		if (type == kCGEventKeyDown && kc == 0x35 &&
			(flags & kCGEventFlagMaskControl) &&
			(flags & kCGEventFlagMaskAlternate) &&
			(flags & kCGEventFlagMaskCommand)) {
			goDarwinEscapeRemote();
			return NULL;
		}
		goDarwinRemoteKey((int)kc, (type == kCGEventKeyDown) ? 1 : 0);
		return NULL;
	}

	case kCGEventFlagsChanged: {
		CGKeyCode kc = (CGKeyCode)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
		if (kc == 0x39) {
			goDarwinRemoteKey(0x39, 1);
			goDarwinRemoteKey(0x39, 0);
			return NULL;
		}
		int down = modifierIsDown(kc, CGEventGetFlags(event));
		goDarwinRemoteKey((int)kc, down);
		return NULL;
	}

	default:
		return event;
	}
}

static void *tapThreadMain(void *arg) {
	CGEventMask mask =
		CGEventMaskBit(kCGEventMouseMoved) |
		CGEventMaskBit(kCGEventLeftMouseDown) |
		CGEventMaskBit(kCGEventLeftMouseUp) |
		CGEventMaskBit(kCGEventRightMouseDown) |
		CGEventMaskBit(kCGEventRightMouseUp) |
		CGEventMaskBit(kCGEventOtherMouseDown) |
		CGEventMaskBit(kCGEventOtherMouseUp) |
		CGEventMaskBit(kCGEventLeftMouseDragged) |
		CGEventMaskBit(kCGEventRightMouseDragged) |
		CGEventMaskBit(kCGEventOtherMouseDragged) |
		CGEventMaskBit(kCGEventScrollWheel) |
		CGEventMaskBit(kCGEventKeyDown) |
		CGEventMaskBit(kCGEventKeyUp) |
		CGEventMaskBit(kCGEventFlagsChanged);

	CFMachPortRef tap = CGEventTapCreate(
		kCGHIDEventTap,
		kCGHeadInsertEventTap,
		kCGEventTapOptionDefault,
		mask,
		deskLinkTapCallback,
		NULL
	);
	if (tap == NULL) {
		atomic_store(&g_tapRunning, 0);
		return NULL;
	}
	g_eventTap = tap;
	disableQuartzWarpSuppression();
	enableBackgroundCursorControl();
	CFRunLoopSourceRef src = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, tap, 0);
	g_tapLoop = CFRunLoopGetCurrent();
	CFRunLoopAddSource(g_tapLoop, src, kCFRunLoopCommonModes);
	CGEventTapEnable(tap, true);
	atomic_store(&g_tapRunning, 1);

	CFRunLoopRun();

	CFRelease(src);
	CFRelease(tap);
	g_eventTap = NULL;
	g_tapLoop = NULL;
	atomic_store(&g_tapRunning, 0);
	return NULL;
}

int darwinStartTap(void) {
	if (atomic_load(&g_tapRunning)) {
		return 1;
	}
	if (!AXIsProcessTrusted()) {
		return 0;
	}
	pthread_t tid;
	if (pthread_create(&tid, NULL, tapThreadMain, NULL) != 0) {
		return 0;
	}
	pthread_detach(tid);
	return 1;
}

void darwinStopTap(void) {
	darwinLeaveRemote(-99999, -99999);
	if (g_tapLoop != NULL) {
		CFRunLoopStop(g_tapLoop);
	}
}

int darwinIsTrusted(int promptUser) {
	if (!promptUser) {
		return AXIsProcessTrusted() ? 1 : 0;
	}
	const void *keys[] = { kAXTrustedCheckOptionPrompt };
	const void *vals[] = { kCFBooleanTrue };
	CFDictionaryRef opts = CFDictionaryCreate(
		kCFAllocatorDefault, keys, vals, 1,
		&kCFCopyStringDictionaryKeyCallBacks,
		&kCFTypeDictionaryValueCallBacks
	);
	Boolean ok = AXIsProcessTrustedWithOptions(opts);
	if (opts) CFRelease(opts);
	return ok ? 1 : 0;
}

int darwinIsTapActive(void) {
	return atomic_load(&g_tapRunning);
}

void darwinVirtualBounds(double *outX, double *outY, double *outW, double *outH) {
	CGDirectDisplayID ids[16];
	uint32_t count = 0;
	if (CGGetActiveDisplayList(16, ids, &count) != kCGErrorSuccess || count == 0) {
		CGRect b = CGDisplayBounds(CGMainDisplayID());
		*outX = b.origin.x;
		*outY = b.origin.y;
		*outW = b.size.width;
		*outH = b.size.height;
		return;
	}
	double minX = 1e9, minY = 1e9, maxX = -1e9, maxY = -1e9;
	for (uint32_t i = 0; i < count; i++) {
		CGRect r = CGDisplayBounds(ids[i]);
		if (r.origin.x < minX) minX = r.origin.x;
		if (r.origin.y < minY) minY = r.origin.y;
		if (r.origin.x + r.size.width > maxX) maxX = r.origin.x + r.size.width;
		if (r.origin.y + r.size.height > maxY) maxY = r.origin.y + r.size.height;
	}
	*outX = minX;
	*outY = minY;
	*outW = maxX - minX;
	*outH = maxY - minY;
}

int darwinGetDisplays(dl_display_t *out, int maxCount) {
	CGDirectDisplayID ids[16];
	uint32_t count = 0;
	CGDirectDisplayID mainID = CGMainDisplayID();
	if (CGGetActiveDisplayList(16, ids, &count) != kCGErrorSuccess || count == 0) {
		if (maxCount < 1) return 0;
		CGRect b = CGDisplayBounds(mainID);
		out[0].id = (int)mainID;
		out[0].isMain = 1;
		out[0].x = b.origin.x;
		out[0].y = b.origin.y;
		out[0].w = b.size.width;
		out[0].h = b.size.height;
		return 1;
	}
	int n = 0;
	for (uint32_t i = 0; i < count && n < maxCount; i++) {
		CGRect b = CGDisplayBounds(ids[i]);
		if (b.size.width <= 0 || b.size.height <= 0) continue;
		out[n].id = (int)ids[i];
		out[n].isMain = (ids[i] == mainID) ? 1 : 0;
		out[n].x = b.origin.x;
		out[n].y = b.origin.y;
		out[n].w = b.size.width;
		out[n].h = b.size.height;
		n++;
	}
	return n;
}

long darwinPasteboardSeq(void) {
	@autoreleasepool {
		return (long)[[NSPasteboard generalPasteboard] changeCount];
	}
}

char *darwinGetPasteboardText(void) {
	@autoreleasepool {
		NSString *s = [[NSPasteboard generalPasteboard] stringForType:NSPasteboardTypeString];
		if (s == nil || [s length] == 0) {
			return NULL;
		}
		const char *utf8 = [s UTF8String];
		return utf8 ? strdup(utf8) : NULL;
	}
}

void darwinSetPasteboardText(const char *utf8) {
	if (utf8 == NULL) return;
	@autoreleasepool {
		NSString *str = [NSString stringWithUTF8String:utf8];
		if (str == nil) return;
		NSPasteboard *pb = [NSPasteboard generalPasteboard];
		[pb clearContents];
		[pb setString:str forType:NSPasteboardTypeString];
	}
}

static void runMainSync(void (^block)(void)) {
	if ([NSThread isMainThread]) {
		block();
	} else {
		dispatch_sync(dispatch_get_main_queue(), block);
	}
}

char *darwinGetPasteboardFiles(const char *stageDir) {
	__block char *result = NULL;
	runMainSync(^{
		@autoreleasepool {
			NSPasteboard *pb = [NSPasteboard generalPasteboard];
			NSDictionary *opts = @{ NSPasteboardURLReadingFileURLsOnlyKey: @YES };
			NSArray<NSURL *> *urls = [pb readObjectsForClasses:@[[NSURL class]] options:opts];
			if (urls != nil && [urls count] > 0) {
				NSMutableArray<NSString *> *valid = [NSMutableArray array];
				NSFileManager *fm = [NSFileManager defaultManager];
				for (NSURL *u in urls) {
					NSString *p = [u path];
					BOOL isDir = NO;
					if (p != nil && [fm fileExistsAtPath:p isDirectory:&isDir] && !isDir) {
						[valid addObject:p];
					}
				}
				if ([valid count] > 0) {
					NSString *joined = [valid componentsJoinedByString:@"\n"];
					const char *cstr = [joined UTF8String];
					if (cstr != NULL) result = strdup(cstr);
					return;
				}
			}

			// Screenshot-to-clipboard support (PNG/TIFF without plain text string)
			NSString *plain = [pb stringForType:NSPasteboardTypeString];
			if ((plain == nil || [plain length] == 0) && stageDir != NULL) {
				NSData *pngData = [pb dataForType:NSPasteboardTypePNG];
				if (pngData == nil) {
					NSData *tiffData = [pb dataForType:NSPasteboardTypeTIFF];
					if (tiffData != nil) {
						NSBitmapImageRep *rep = [NSBitmapImageRep imageRepWithData:tiffData];
						if (rep != nil) {
							pngData = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
						}
					}
				}
				if (pngData != nil && [pngData length] > 0) {
					NSString *dir = [NSString stringWithUTF8String:stageDir];
					[[NSFileManager defaultManager] createDirectoryAtPath:dir withIntermediateDirectories:YES attributes:nil error:nil];
					NSString *fname = [NSString stringWithFormat:@"screenshot_%lld.png", (long long)time(NULL)];
					NSString *full = [dir stringByAppendingPathComponent:fname];
					if ([pngData writeToFile:full atomically:YES]) {
						const char *cstr = [full UTF8String];
						if (cstr != NULL) result = strdup(cstr);
					}
				}
			}
		}
	});
	return result;
}

void darwinSetPasteboardFiles(const char *newlinePaths) {
	if (newlinePaths == NULL) return;
	NSString *raw = [NSString stringWithUTF8String:newlinePaths];
	if (raw == nil || [raw length] == 0) return;

	runMainSync(^{
		@autoreleasepool {
			NSArray<NSString *> *lines = [raw componentsSeparatedByString:@"\n"];
			NSMutableArray<NSURL *> *urls = [NSMutableArray array];
			NSFileManager *fm = [NSFileManager defaultManager];
			for (NSString *line in lines) {
				if ([line length] > 0 && [fm fileExistsAtPath:line]) {
					NSURL *u = [NSURL fileURLWithPath:line];
					if (u != nil) [urls addObject:u];
				}
			}
			if ([urls count] > 0) {
				NSPasteboard *pb = [NSPasteboard generalPasteboard];
				[pb clearContents];
				[pb writeObjects:urls];
			}
		}
	});
}

void darwinInjectMouseAbs(double x, double y) {
	CGEventRef ev = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, CGPointMake(x, y), kCGMouseButtonLeft);
	if (ev) {
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}
