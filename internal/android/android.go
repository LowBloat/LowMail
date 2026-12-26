// Package android is what the app needs from Android itself: the folders the
// system gives it, saving a file where the person chooses, opening links,
// notifications. GoRequests.java, in packaging/android, does the work.
//
// Everything can be called on the other systems, where it fails or does
// nothing, so callers need runtime.GOOS and no build tags. Methods that ask
// the person something return when they answered: call them from a bound
// method or a goroutine, never from the main thread (InvokeSync).
package android

import "time"

// location is the time zone Java knows: by its name, or, for the ones that
// have none in the system's database ("GMT+03:00"), by its offset now.
func location(name string, offset int) *time.Location {
	if l, err := time.LoadLocation(name); err == nil && name != "" && name != "Local" {
		return l
	}
	return time.FixedZone(name, offset)
}
