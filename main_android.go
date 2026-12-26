package main

import "github.com/wailsapp/wails/v3/pkg/application"

// Android loads the app as a library: its activity calls main, not the
// runtime of Go.
func init() { application.RegisterAndroidMain(main) }
