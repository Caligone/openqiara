//go:build !darwin && !windows

package main

import "fmt"

// runWindow opens the guide in the browser: on Linux, the window would need
// WebKitGTK 4.0, which recent distributions no longer ship. The installer
// runs until stopped.
func runWindow(url string) {
	fmt.Println("OpenQiara installer:", url)
	openBrowser(url)
	select {}
}
