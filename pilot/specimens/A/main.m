#import <AppKit/AppKit.h>
#import "counter.h"

@interface CounterApp : NSObject <NSApplicationDelegate>
@end

@implementation CounterApp {
    Counter _counter;
    NSWindowController *_panel;
    NSTextField *_display;
}

- (void)render {
    _display.stringValue = [NSString stringWithFormat:@"Count %u", _counter.value];
}

- (void)increment:(id)sender {
    counter_increment(&_counter);
    [self render];
}

- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    _counter = counter_new();
    NSWindow *window = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, 300, 160)
        styleMask:(NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskMiniaturizable)
        backing:NSBackingStoreBuffered defer:NO];
    window.title = @"Pilot Counter";
    [window center];
    _panel = [[NSWindowController alloc] initWithWindow:window];
    _display = [NSTextField labelWithString:@""];
    _display.frame = NSMakeRect(32, 103, 236, 25);
    [_display setAccessibilityIdentifier:@"count"];
    [self render];
    [window.contentView addSubview:_display];
    NSButton *button = [NSButton buttonWithTitle:@"Increment" target:self action:@selector(increment:)];
    button.frame = NSMakeRect(27, 38, 140, 36);
    [button setAccessibilityIdentifier:@"increment"];
    [window.contentView addSubview:button];
    [NSApp activateIgnoringOtherApps:YES];
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)application hasVisibleWindows:(BOOL)visible {
    if (!visible) [_panel showWindow:self];
    return YES;
}
- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)sender { return YES; }
@end

int main(void) {
    @autoreleasepool {
        NSApplication *app = [NSApplication sharedApplication];
        [app setActivationPolicy:NSApplicationActivationPolicyRegular];
        NSMenu *bar = [NSMenu new];
        NSMenuItem *root = [NSMenuItem new];
        [bar addItem:root];
        NSMenu *menu = [[NSMenu alloc] initWithTitle:@"Pilot Counter"];
        [menu addItemWithTitle:@"Quit Pilot Counter" action:@selector(terminate:) keyEquivalent:@"q"];
        root.submenu = menu;
        app.mainMenu = bar;
        __attribute__((objc_precise_lifetime)) CounterApp *delegate = [CounterApp new];
        app.delegate = delegate;
        [app run];
    }
    return 0;
}
