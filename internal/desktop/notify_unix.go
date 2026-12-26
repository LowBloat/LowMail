//go:build darwin || (linux && !android)

package desktop

import (
	"context"
	"log/slog"
	"sync"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// systemNotifier is Wails' notification service: the notification center of
// macOS, the notification daemon on Linux. It is not one of the app's Services
// since it cannot start in every copy (macOS wants an app bundle), and Wails
// would not run the app then.
type systemNotifier struct {
	service *notifications.NotificationService
	start   func() error
}

func newNotifier(_ bool, clicked func()) notifier {
	n := &systemNotifier{service: notifications.New()}
	n.service.OnNotificationResponse(func(notifications.NotificationResult) { clicked() })
	n.start = sync.OnceValue(func() error {
		return n.service.ServiceStartup(context.Background(), application.ServiceOptions{})
	})
	return n
}

func (n *systemNotifier) notify(title, body, tag string) error {
	allowed, err := n.allowed()
	if err != nil {
		return err
	}
	if !allowed {
		slog.Debug("notifications are turned off for the app")
		return nil
	}
	if tag == "" {
		tag = uuid.NewString()
	}
	// One with the same ID replaces the last.
	return n.service.SendNotification(notifications.NotificationOptions{ID: tag, Title: title, Body: body})
}

// allowed asks the user the first time, on macOS.
func (n *systemNotifier) allowed() (bool, error) {
	if err := n.start(); err != nil {
		return false, err
	}
	if allowed, err := n.service.CheckNotificationAuthorization(); err != nil || allowed {
		return allowed, err
	}
	return n.service.RequestNotificationAuthorization()
}
