package desktop

import "github.com/LowBloat/LowMail/internal/android"

type androidNotifier struct{}

func newNotifier(bool, func()) notifier { return androidNotifier{} }

func (androidNotifier) notify(title, body, tag string) error { return android.Notify(title, body, tag) }

func (androidNotifier) allowed() (bool, error) { return android.NotificationsAllowed() }
