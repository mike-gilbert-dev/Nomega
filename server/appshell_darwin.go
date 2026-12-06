//go:build darwin

package main

// When the launcher runs as Nomega.app, macOS gives it a Dock icon. A plain
// Go program doesn't answer the Dock, so clicking the icon would do nothing
// and Quit would hang. This file runs a minimal Cocoa app on the main thread
// so that:
//
//   - clicking the Dock icon opens the library in the browser again,
//   - Quit (Dock menu, Nomega menu, Cmd-Q, logging out) stops the server cleanly,
//   - the Dock menu and the Nomega menu offer Open Nomega and Show Library in Finder.
//
// It uses purego to call Apple's frameworks without cgo, so builds still
// cross-compile from Windows with CGO_ENABLED=0. A bare launcher file (not
// inside an .app, e.g. started from Terminal) runs exactly as before.

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	activationPolicyRegular = 0 // NSApplicationActivationPolicyRegular: normal app with a Dock icon
	terminateNow            = 1 // NSTerminateNow
	terminateLater          = 2 // NSTerminateLater: we exit once the server has stopped
)

var (
	selAlloc          = objc.RegisterName("alloc")
	selNew            = objc.RegisterName("new")
	selInitWithTitle  = objc.RegisterName("initWithTitle:")
	selInitMenuItem   = objc.RegisterName("initWithTitle:action:keyEquivalent:")
	selAddItem        = objc.RegisterName("addItem:")
	selSetTarget      = objc.RegisterName("setTarget:")
	selSetSubmenu     = objc.RegisterName("setSubmenu:")
	selSeparatorItem  = objc.RegisterName("separatorItem")
	selStringWithUTF8 = objc.RegisterName("stringWithUTF8String:")
	selTerminate      = objc.RegisterName("terminate:")
	selOpenLibrary    = objc.RegisterName("nomegaOpenLibrary:")
	selShowLibrary    = objc.RegisterName("nomegaShowLibrary:")
)

// Cocoa objects created once and kept for the life of the process.
var (
	appDelegate objc.ID
	dockMenu    objc.ID
)

func init() {
	// Cocoa must run on the process's main thread. init runs there, so pin
	// the main goroutine to it before the scheduler can move it.
	if inAppBundle() {
		runtime.LockOSThread()
	}
}

func inAppBundle() bool {
	exe, err := os.Executable()
	return err == nil && appBundlePath(exe) != ""
}

// runApp runs the launcher. Inside Nomega.app the main thread runs Cocoa and
// the server runs on another goroutine; the process exits when serve returns.
func runApp(serve func(*appShell) int) {
	sh := &appShell{}
	if !inAppBundle() {
		os.Exit(serve(sh))
	}
	app, err := startCocoa(sh)
	if err != nil {
		log.Printf("Dock support unavailable: %v", err)
		os.Exit(serve(sh))
	}
	go func() { os.Exit(serve(sh)) }()
	app.Send(objc.RegisterName("run"))
	select {} // run doesn't normally return; the serve goroutine ends the process
}

func startCocoa(sh *appShell) (objc.ID, error) {
	if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_NOW); err != nil {
		return 0, fmt.Errorf("loading AppKit: %w", err)
	}

	class, err := objc.RegisterClass("NomegaAppDelegate", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		{
			// Dock icon clicked (or the app opened again from Finder).
			Cmd: objc.RegisterName("applicationShouldHandleReopen:hasVisibleWindows:"),
			Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ bool) bool {
				go sh.openLibrary()
				return false
			},
		},
		{
			// Quit from anywhere, including logout and shutdown.
			Cmd: objc.RegisterName("applicationShouldTerminate:"),
			Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) uint {
				if sh.requestQuit() {
					return terminateLater
				}
				return terminateNow
			},
		},
		{
			Cmd: objc.RegisterName("applicationDockMenu:"),
			Fn:  func(_ objc.ID, _ objc.SEL, _ objc.ID) objc.ID { return dockMenu },
		},
		{
			Cmd: selOpenLibrary,
			Fn:  func(_ objc.ID, _ objc.SEL, _ objc.ID) { go sh.openLibrary() },
		},
		{
			Cmd: selShowLibrary,
			Fn:  func(_ objc.ID, _ objc.SEL, _ objc.ID) { go showInFinder(sh.libraryRoot()) },
		},
	})
	if err != nil {
		return 0, err
	}

	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(selNew)
	defer pool.Send(objc.RegisterName("drain"))

	appDelegate = objc.ID(class).Send(selNew)
	app := objc.ID(objc.GetClass("NSApplication")).Send(objc.RegisterName("sharedApplication"))
	app.Send(objc.RegisterName("setActivationPolicy:"), activationPolicyRegular)
	app.Send(objc.RegisterName("setDelegate:"), appDelegate)

	// The "Nomega" menu shown in the menu bar while the app is active.
	// Quit has no target, so it goes to NSApp (and then to our delegate).
	appMenu := newMenu("Nomega")
	appMenu.Send(selAddItem, newMenuItem("Open Nomega", selOpenLibrary, "o", appDelegate))
	appMenu.Send(selAddItem, newMenuItem("Show Library in Finder", selShowLibrary, "", appDelegate))
	appMenu.Send(selAddItem, objc.ID(objc.GetClass("NSMenuItem")).Send(selSeparatorItem))
	appMenu.Send(selAddItem, newMenuItem("Quit Nomega", selTerminate, "q", 0))
	appItem := objc.ID(objc.GetClass("NSMenuItem")).Send(selNew)
	appItem.Send(selSetSubmenu, appMenu)
	mainMenu := newMenu("")
	mainMenu.Send(selAddItem, appItem)
	app.Send(objc.RegisterName("setMainMenu:"), mainMenu)

	// Right-clicking the Dock icon. macOS adds Options and Quit itself.
	dockMenu = newMenu("")
	dockMenu.Send(selAddItem, newMenuItem("Open Nomega", selOpenLibrary, "", appDelegate))
	dockMenu.Send(selAddItem, newMenuItem("Show Library in Finder", selShowLibrary, "", appDelegate))

	return app, nil
}

func nsString(s string) objc.ID {
	return objc.ID(objc.GetClass("NSString")).Send(selStringWithUTF8, s)
}

func newMenu(title string) objc.ID {
	return objc.ID(objc.GetClass("NSMenu")).Send(selAlloc).Send(selInitWithTitle, nsString(title))
}

func newMenuItem(title string, action objc.SEL, key string, target objc.ID) objc.ID {
	item := objc.ID(objc.GetClass("NSMenuItem")).Send(selAlloc).Send(selInitMenuItem, nsString(title), action, nsString(key))
	if target != 0 {
		item.Send(selSetTarget, target)
	}
	return item
}

// restartApp starts the newly installed app as a new instance and returns so
// this one can exit. The new instance gets -restarted, so it waits for this
// one to let go of the ports.
func restartApp(app string, args []string) error {
	return exec.Command("open", append([]string{"-n", app, "--args"}, args...)...).Run()
}

// showInFinder opens the library folder, or the folder that should hold it
// if the library isn't there.
func showInFinder(root string) {
	if root == "" {
		return
	}
	if _, err := os.Stat(root); err != nil {
		root = filepath.Dir(root)
	}
	cmd := exec.Command("open", root)
	if cmd.Start() == nil {
		_ = cmd.Wait()
	}
}

// originalAppPath undoes App Translocation. When an app that came from a
// download is opened without having been moved by Finder, macOS runs it from
// a random read-only copy (…/AppTranslocation/<id>/d/Nomega.app), so "the
// library next to the program" isn't there. This asks macOS where the app
// really is. On any failure it returns exe unchanged, and the UI explains
// that the library wasn't found.
func originalAppPath(exe string) string {
	if !strings.Contains(exe, "/AppTranslocation/") {
		return exe
	}
	app := appBundlePath(exe)
	if app == "" {
		return exe
	}
	orig, err := untranslocate(app)
	if err != nil {
		log.Printf("App Translocation: couldn't find the app's real location: %v", err)
		return exe
	}
	rel, err := filepath.Rel(app, exe)
	if err != nil {
		return exe
	}
	return filepath.Join(orig, rel)
}

func untranslocate(path string) (string, error) {
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return "", err
	}
	sec, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return "", err
	}
	origSym, err := purego.Dlsym(sec, "SecTranslocateCreateOriginalPathForURL")
	if err != nil {
		return "", err
	}

	// CoreFoundation's Boolean is one byte, so uint8 rather than bool.
	var (
		urlFromPath  func(alloc uintptr, buf *byte, n int, isDir uint8) uintptr
		pathFromURL  func(url uintptr, resolve uint8, buf *byte, max int) uint8
		cfRelease    func(ref uintptr)
		originalPath func(url uintptr, errOut *uintptr) uintptr
	)
	purego.RegisterLibFunc(&urlFromPath, cf, "CFURLCreateFromFileSystemRepresentation")
	purego.RegisterLibFunc(&pathFromURL, cf, "CFURLGetFileSystemRepresentation")
	purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
	purego.RegisterFunc(&originalPath, origSym)

	b := []byte(path)
	u := urlFromPath(0, &b[0], len(b), 1)
	if u == 0 {
		return "", errors.New("couldn't make a URL for " + path)
	}
	defer cfRelease(u)
	var cfErr uintptr
	o := originalPath(u, &cfErr)
	if o == 0 {
		if cfErr != 0 {
			cfRelease(cfErr)
		}
		return "", errors.New("macOS didn't return the original location")
	}
	defer cfRelease(o)
	buf := make([]byte, 4096)
	if pathFromURL(o, 1, &buf[0], len(buf)) == 0 {
		return "", errors.New("couldn't read the original location")
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		buf = buf[:i]
	}
	return string(buf), nil
}
