//go:build !linux

package sdcard

// dropCache: macOS and Windows open the raw device, which has no cache.
func dropCache(Card) {}
