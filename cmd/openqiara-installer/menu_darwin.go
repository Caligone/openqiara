package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa
#import <Cocoa/Cocoa.h>

// macOS sends Cmd+C, Cmd+V and the like to the page through the menu bar:
// without an Edit menu, copy and paste do nothing in the window.
static void addMenus(void) {
	NSMenu *bar = [[NSMenu alloc] init];

	NSMenuItem *appItem = [[NSMenuItem alloc] init];
	NSMenu *app = [[NSMenu alloc] init];
	[app addItemWithTitle:@"Quitter l'installateur" action:@selector(terminate:) keyEquivalent:@"q"];
	[appItem setSubmenu:app];
	[bar addItem:appItem];

	NSMenuItem *editItem = [[NSMenuItem alloc] init];
	NSMenu *edit = [[NSMenu alloc] initWithTitle:@"Édition"];
	[edit addItemWithTitle:@"Annuler" action:@selector(undo:) keyEquivalent:@"z"];
	[edit addItemWithTitle:@"Rétablir" action:@selector(redo:) keyEquivalent:@"Z"];
	[edit addItem:[NSMenuItem separatorItem]];
	[edit addItemWithTitle:@"Couper" action:@selector(cut:) keyEquivalent:@"x"];
	[edit addItemWithTitle:@"Copier" action:@selector(copy:) keyEquivalent:@"c"];
	[edit addItemWithTitle:@"Coller" action:@selector(paste:) keyEquivalent:@"v"];
	[edit addItemWithTitle:@"Tout sélectionner" action:@selector(selectAll:) keyEquivalent:@"a"];
	[editItem setSubmenu:edit];
	[bar addItem:editItem];

	[NSApp setMainMenu:bar];
}
*/
import "C"

// addMenus gives the window a menu bar with Edit, for copy and paste. To be
// called on the main thread, once the window exists.
func addMenus() { C.addMenus() }
