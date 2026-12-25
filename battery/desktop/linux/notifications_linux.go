//go:build linux && (amd64 || arm64)

package linux

import (
	"context"
	"fmt"
	"html"
	"runtime"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/gtk"
)

const maxShownNotifications = 64

type shownNotification struct {
	handle uintptr
	id     int32 // the service's id
	n      desktop.Notification
}

// libnotify calls these on the GTK thread, with the notification's token last.
var (
	notificationClickCallback = ffi.NewCallback(func(a *ffi.Args) uintptr {
		s := toolkitOwner.Load()
		if s == nil {
			return 0
		}
		if shown, ok := s.forgetNotification(a.Int[2]); ok && s.cfg.OnNotificationClick != nil {
			s.cfg.OnNotificationClick(shown.n)
		}
		return 0
	})
	notificationClosedCallback = ffi.NewCallback(func(a *ffi.Args) uintptr {
		if s := toolkitOwner.Load(); s != nil {
			s.forgetNotification(a.Int[1])
		}
		return 0
	})
	notificationReleaseCallback = ffi.NewCallback(func(a *ffi.Args) uintptr {
		capsCall(gtk.Sym.GObjectUnref, a.Int[0])
		return 0 // G_SOURCE_REMOVE
	})
)

func (s *linuxShell) Notifier() desktop.Notifier { return s }

func (s *linuxShell) Show(ctx context.Context, n desktop.Notification) error {
	ctx = capsContext(ctx)
	if ctx.Err() != nil {
		return desktop.ErrCancelled
	}
	if !capsValidText(n.Title) || !capsValidText(n.Subtitle) || !capsValidText(n.Body) {
		return capsInvalid("notification must be valid text")
	}
	op := newCapsOperation(s, false, false)
	if err := s.launchCaps(ctx, op, func() error {
		if err := s.showNotification(ctx, n); err != nil {
			return err
		}
		op.close(capsResult{})
		return nil
	}); err != nil {
		return err
	}
	return s.waitCaps(ctx, op).err
}

func (s *linuxShell) showNotification(ctx context.Context, n desktop.Notification) error {
	if err := s.initNotifications(); err != nil {
		return err
	}
	body := n.Body
	if n.Subtitle != "" {
		body = n.Subtitle + "\n" + body
	}
	caps := notificationCaps()
	// A failed query answers no capabilities, so only an explicit plain body goes raw.
	if !caps["body"] || caps["body-markup"] {
		body = html.EscapeString(body)
	}
	title, content := capsCString(n.Title), capsCString(body)
	notification := capsCall(gtk.Sym.NotifyNotificationNew, uintptr(unsafe.Pointer(&title[0])), uintptr(unsafe.Pointer(&content[0])), 0)
	runtime.KeepAlive(title)
	runtime.KeepAlive(content)
	if notification == 0 {
		return fmt.Errorf("desktop/linux: create notification")
	}
	token := uintptr(0)
	if caps["actions"] && gtk.Sym.NotifyNotificationAddAction != 0 {
		token = capsNextID.Add(1)
		action, label := capsCString("default"), capsCString(dialogOpen.Text(ctx))
		capsCall(gtk.Sym.NotifyNotificationAddAction, notification, uintptr(unsafe.Pointer(&action[0])),
			uintptr(unsafe.Pointer(&label[0])), notificationClickCallback, token, 0)
		runtime.KeepAlive(action)
		runtime.KeepAlive(label)
		capsConnect(notification, "closed", notificationClosedCallback, token)
	}
	var nativeError uintptr
	shown := capsCall(gtk.Sym.NotifyNotificationShow, notification, uintptr(unsafe.Pointer(&nativeError)))
	runtime.KeepAlive(&nativeError)
	if nativeError != 0 {
		capsCall(gtk.Sym.GErrorFree, nativeError)
	}
	if shown != 0 && token != 0 {
		s.rememberNotification(token, notification, n)
		return nil
	}
	capsCall(gtk.Sym.GObjectUnref, notification)
	if shown == 0 {
		return fmt.Errorf("desktop/linux: show notification")
	}
	return nil
}

func (s *linuxShell) initNotifications() error {
	if gtk.Sym.NotifyInit == 0 || gtk.Sym.NotifySetAppName == 0 || gtk.Sym.NotifyGetServerCaps == 0 || gtk.Sym.NotifyNotificationNew == 0 || gtk.Sym.NotifyNotificationShow == 0 {
		return desktop.ErrUnsupported
	}
	appName := s.cfg.Title
	if appName == "" {
		appName = "GoFastr"
	}
	app := capsCString(appName)
	defer runtime.KeepAlive(app)
	if capsCall(gtk.Sym.NotifyInit, uintptr(unsafe.Pointer(&app[0]))) == 0 {
		return fmt.Errorf("desktop/linux: initialize notifications")
	}
	// notify_init keeps the first caller's name; a later shell sets its own.
	capsCall(gtk.Sym.NotifySetAppName, uintptr(unsafe.Pointer(&app[0])))
	return nil
}

func notificationCaps() map[string]bool {
	list := capsCall(gtk.Sym.NotifyGetServerCaps)
	if list == 0 {
		return nil
	}
	defer capsCall(gtk.Sym.GListFreeFull, list, gtk.Sym.GFree)
	type glist struct{ data, next, previous uintptr }
	caps := map[string]bool{}
	for node := list; node != 0; {
		item := *(*glist)(capsNativePointer(node))
		caps[capsGoString(item.data)] = true
		node = item.next
	}
	return caps
}

func (s *linuxShell) rememberNotification(token, handle uintptr, n desktop.Notification) {
	name, id := capsCString("id"), new(int32)
	capsCall(gtk.Sym.GObjectGet, handle, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(id)), 0)
	runtime.KeepAlive(name)
	runtime.KeepAlive(id)
	// A restarted service reuses ids, and libnotify matches a click by id alone.
	oldest := token
	for held, shown := range s.notifications {
		if shown.id == *id {
			s.forgetNotification(held)
		} else {
			oldest = min(oldest, held)
		}
	}
	if len(s.notifications) >= maxShownNotifications {
		s.forgetNotification(oldest)
	}
	if s.notifications == nil {
		s.notifications = make(map[uintptr]shownNotification)
	}
	s.notifications[token] = shownNotification{handle: handle, id: *id, n: n}
}

// forgetNotification releases one when idle: libnotify still uses it after a callback returns.
func (s *linuxShell) forgetNotification(token uintptr) (shownNotification, bool) {
	shown, ok := s.notifications[token]
	if ok {
		delete(s.notifications, token)
		capsCall(gtk.Sym.GIdleAdd, notificationReleaseCallback, shown.handle)
	}
	return shown, ok
}

func (s *linuxShell) forgetNotifications() {
	for token := range s.notifications {
		s.forgetNotification(token)
	}
}
