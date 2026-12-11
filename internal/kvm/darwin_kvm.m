//go:build darwin

#import <Cocoa/Cocoa.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ApplicationServices/ApplicationServices.h>
#import <IOKit/hidsystem/IOLLEvent.h>
#include <math.h>
#include <pthread.h>
#include <stdatomic.h>
#include "darwin_kvm.h"

extern void goDarwinLocalMouse(double x, double y, double dx, double dy);
extern void goDarwinRemoteDelta(double dx, double dy);
extern void goDarwinRemoteButton(int btn, int down);
extern void goDarwinRemoteWheel(int dy, int dx);
extern void goDarwinRemoteKey(int keyCode, int down);
extern void goDarwinEscapeRemote(void);

static atomic_int g_remoteActive = 0;
static atomic_int g_tapRunning = 0;
static CFMachPortRef g_eventTap = NULL;
static CFRunLoopRef g_tapLoop = NULL;

static NSWindow *g_shieldWindow = nil;
static NSCursor *g_emptyCursor = nil;
static int g_cursorHidden = 0;

static CGPoint g_parkedCenter = {0, 0};
static double g_warpDeltaX = 0;
static double g_warpDeltaY = 0;
static int g_warpPending = 0;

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

@interface DeskLinkShieldView : NSView
@end

@implementation DeskLinkShieldView
- (void)resetCursorRects {
	if (g_emptyCursor != nil) {
		[self addCursorRect:[self bounds] cursor:g_emptyCursor];
	}
}
@end

@interface DeskLinkShieldWindow : NSWindow
@end

@implementation DeskLinkShieldWindow
- (BOOL)canBecomeKeyWindow { return NO; }
- (BOOL)canBecomeMainWindow { return NO; }
@end

static void ensureEmptyCursorAndShield(CGPoint quartzCenter) {
	if (g_emptyCursor == nil) {
		NSImage *img = [[NSImage alloc] initWithSize:NSMakeSize(16, 16)];
		[img lockFocus];
		[[NSColor clearColor] set];
		NSRectFill(NSMakeRect(0, 0, 16, 16));
		[img unlockFocus];
		g_emptyCursor = [[NSCursor alloc] initWithImage:img hotSpot:NSMakePoint(8, 8)];
	}

	NSScreen *primary = [[NSScreen screens] firstObject];
	CGFloat primaryH = primary ? primary.frame.size.height : 900.0;
	CGFloat cocoaX = quartzCenter.x - 16.0;
	CGFloat cocoaY = (primaryH - quartzCenter.y) - 16.0;
	NSRect rect = NSMakeRect(cocoaX, cocoaY, 32.0, 32.0);

	if (g_shieldWindow == nil) {
		g_shieldWindow = [[DeskLinkShieldWindow alloc]
			initWithContentRect:rect
			styleMask:NSWindowStyleMaskBorderless
			backing:NSBackingStoreBuffered
			defer:NO];
		[g_shieldWindow setBackgroundColor:[NSColor clearColor]];
		[g_shieldWindow setOpaque:NO];
		[g_shieldWindow setHasShadow:NO];
		[g_shieldWindow setAlphaValue:0.01];
		[g_shieldWindow setIgnoresMouseEvents:NO];
		[g_shieldWindow setLevel:kCGMaximumWindowLevel];
		[g_shieldWindow setCollectionBehavior:(
			NSWindowCollectionBehaviorCanJoinAllSpaces |
			NSWindowCollectionBehaviorFullScreenAuxiliary |
			NSWindowCollectionBehaviorStationary |
			NSWindowCollectionBehaviorIgnoresCycle
		)];
		DeskLinkShieldView *view = [[DeskLinkShieldView alloc] initWithFrame:NSMakeRect(0, 0, 32, 32)];
		[g_shieldWindow setContentView:view];
	} else {
		[g_shieldWindow setFrame:rect display:NO];
	}
}

static CGPoint mainScreenQuartzCenter(void) {
	CGRect b = CGDisplayBounds(CGMainDisplayID());
	return CGPointMake(CGRectGetMidX(b), CGRectGetMidY(b));
}

void darwinEnterRemote(void) {
	disableQuartzWarpSuppression();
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
	CGWarpMouseCursorPosition(center);
	CGAssociateMouseAndMouseCursorPosition(false);

	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			ensureEmptyCursorAndShield(center);
			[g_shieldWindow orderFrontRegardless];
			[g_shieldWindow invalidateCursorRectsForView:[g_shieldWindow contentView]];
			if (g_emptyCursor) {
				[g_emptyCursor set];
			}
			if (!g_cursorHidden) {
				CGDisplayHideCursor(kCGNullDirectDisplay);
				g_cursorHidden = 1;
			}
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

	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			if (g_shieldWindow != nil) {
				[g_shieldWindow orderOut:nil];
			}
			if (g_cursorHidden) {
				CGDisplayShowCursor(kCGNullDirectDisplay);
				g_cursorHidden = 0;
			}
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
		if (type == kCGEventMouseMoved ||
			type == kCGEventLeftMouseDragged ||
			type == kCGEventRightMouseDragged ||
			type == kCGEventOtherMouseDragged) {
			CGPoint loc = CGEventGetLocation(event);
			double dx = (double)CGEventGetIntegerValueField(event, kCGMouseEventDeltaX);
			double dy = (double)CGEventGetIntegerValueField(event, kCGMouseEventDeltaY);
			if (dx != 0 || dy != 0) {
				goDarwinLocalMouse(loc.x, loc.y, dx, dy);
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

		// Cancel out synthetic delta generated by CGWarpMouseCursorPosition(center)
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

		// Re-pin if a Space transition or foreground app re-associated mouse cursor
		CGPoint loc = CGEventGetLocation(event);
		if (fabs(loc.x - g_parkedCenter.x) > 1.5 || fabs(loc.y - g_parkedCenter.y) > 1.5) {
			CGWarpMouseCursorPosition(g_parkedCenter);
			CGAssociateMouseAndMouseCursorPosition(false);
			g_warpDeltaX = round(g_parkedCenter.x - loc.x);
			g_warpDeltaY = round(g_parkedCenter.y - loc.y);
			g_warpPending = 12;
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

void darwinInjectMouseAbs(double x, double y) {
	CGEventRef ev = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, CGPointMake(x, y), kCGMouseButtonLeft);
	if (ev) {
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}
