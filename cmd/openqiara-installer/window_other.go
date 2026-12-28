//go:build !darwin && !windows

package main

import "fmt"

// runWindow opens the guide in the browser: on Linux, the window would need
// WebKitGTK 4.0, which recent distributions no longer ship. The installer
// runs until stopped.
func runWindow(url string) {
	fmt.Println("Installateur OpenQiara :", url)
	fmt.Println("Ctrl+C pour quitter, une fois l'installation finie.")
	openBrowser(url)
	select {}
}
