//go:build darwin

package syswin

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#import <Cocoa/Cocoa.h>

static id g_origWinDel = nil;
static NSWindow *g_mainWin = nil;
static int g_allowClose = 0;

@interface DeskLinkWinDelegate : NSObject <NSWindowDelegate>
@end

@implementation DeskLinkWinDelegate
- (id)forwardingTargetForSelector:(SEL)aSelector {
	return g_origWinDel;
}
- (BOOL)windowShouldClose:(NSWindow *)sender {
	if (g_allowClose) {
		return YES;
	}
	[sender orderOut:nil];
	return NO;
}
- (void)windowWillClose:(NSNotification *)notification {
	if (g_origWinDel && [g_origWinDel respondsToSelector:@selector(windowWillClose:)]) {
		[g_origWinDel windowWillClose:notification];
	}
}
@end

@interface DeskLinkAppDelegate : NSObject <NSApplicationDelegate>
@property (nonatomic, assign) id origAppDel;
@end

@implementation DeskLinkAppDelegate
- (id)forwardingTargetForSelector:(SEL)aSelector {
	return self.origAppDel;
}
- (BOOL)applicationShouldHandleReopen:(NSApplication *)theApplication hasVisibleWindows:(BOOL)flag {
	if (g_mainWin != nil) {
		[g_mainWin makeKeyAndOrderFront:nil];
		[NSApp activateIgnoringOtherApps:YES];
	}
	return YES;
}
- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)sender {
	g_allowClose = 1;
	return NSTerminateNow;
}
@end

static void setupDeskLinkWindow(void *winPtr) {
	@autoreleasepool {
		[NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
		NSString *icnsPath = [[NSBundle mainBundle] pathForResource:@"DeskLink" ofType:@"icns"];
		if (icnsPath != nil) {
			NSImage *appIcon = [[NSImage alloc] initWithContentsOfFile:icnsPath];
			if (appIcon != nil) {
				[NSApp setApplicationIconImage:appIcon];
			}
		}
		NSWindow *w = (NSWindow *)winPtr;
		g_mainWin = w;
		if (w) {
			g_origWinDel = [w delegate];
			[w setDelegate:[[DeskLinkWinDelegate alloc] init]];
			[w center];
		}

		id curAppDel = [NSApp delegate];
		if (![curAppDel isKindOfClass:[DeskLinkAppDelegate class]]) {
			DeskLinkAppDelegate *appDel = [[DeskLinkAppDelegate alloc] init];
			appDel.origAppDel = curAppDel;
			[NSApp setDelegate:appDel];
		}

		NSMenu *menubar = [[NSMenu alloc] init];
		NSMenuItem *appMenuItem = [[NSMenuItem alloc] init];
		[menubar addItem:appMenuItem];
		NSMenu *appMenu = [[NSMenu alloc] init];
		[appMenu addItemWithTitle:@"Hide Window" action:@selector(performClose:) keyEquivalent:@"w"];
		[appMenu addItem:[NSMenuItem separatorItem]];
		[appMenu addItemWithTitle:@"Quit DeskLink" action:@selector(terminate:) keyEquivalent:@"q"];
		[appMenuItem setSubmenu:appMenu];

		NSMenuItem *editMenuItem = [[NSMenuItem alloc] init];
		[menubar addItem:editMenuItem];
		NSMenu *editMenu = [[NSMenu alloc] initWithTitle:@"Edit"];
		[editMenu addItemWithTitle:@"Cut" action:@selector(cut:) keyEquivalent:@"x"];
		[editMenu addItemWithTitle:@"Copy" action:@selector(copy:) keyEquivalent:@"c"];
		[editMenu addItemWithTitle:@"Paste" action:@selector(paste:) keyEquivalent:@"v"];
		[editMenu addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
		[editMenuItem setSubmenu:editMenu];

		[NSApp setMainMenu:menubar];
		[NSApp activateIgnoringOtherApps:YES];
	}
}

static void allowDeskLinkRealClose(void) {
	g_allowClose = 1;
}
*/
import "C"

import (
	"fmt"

	"github.com/webview/webview_go"
)

var terminateFn func()

func RequestQuit() bool {
	if terminateFn != nil {
		terminateFn()
		return true
	}
	return false
}

func RunWindow(title, url string, width, height int, onBeforeQuit func()) error {
	w := webview.New(false)
	if w == nil {
		return fmt.Errorf("failed to initialize macOS WKWebView")
	}
	defer func() {
		if onBeforeQuit != nil {
			onBeforeQuit()
		}
		w.Destroy()
	}()

	w.SetTitle(title)
	w.SetSize(width, height, webview.HintNone)
	w.Navigate(url)

	C.setupDeskLinkWindow(w.Window())

	terminateFn = func() {
		C.allowDeskLinkRealClose()
		w.Dispatch(func() {
			w.Terminate()
		})
	}

	w.Run()
	return nil
}
