//go:build darwin || windows

package main

import (
	"strings"

	webview "github.com/webview/webview_go"
)

// runWindow shows the guide in a window of its own, macOS's WebKit or
// Windows's WebView2. It runs on the main thread, as macOS wants; closing
// the window quits.
func runWindow(url string) {
	w := webview.New(false)
	defer w.Destroy()
	w.SetTitle("Installer OpenQiara")
	addMenus()
	// Fixed size: each screen is laid out to fit it, without scrolling.
	w.SetSize(680, 780, webview.HintFixed)
	// Links open in the browser, not in the guide's window.
	_ = w.Bind("openURL", func(u string) {
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			openBrowser(u)
		}
	})
	// The end screen's Close button.
	_ = w.Bind("quit", func() { w.Terminate() })
	w.Navigate(url)
	w.Run()
}
