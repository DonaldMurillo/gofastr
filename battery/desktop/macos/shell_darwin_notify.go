//go:build darwin && (arm64 || amd64)

package macos

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func (s *darwinShell) Notifier() desktop.Notifier { return s }

func notificationID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

const unAuthOptions = 1 | 2 | 4

const notifTimeout = 10 * time.Second

const (
	unDefaultAction     = "com.apple.UNNotificationDefaultActionIdentifier"
	notificationPathKey = "gofastr.path"
)

var errNeedsBundle = &desktop.Error{
	Code:    desktop.CodeUnsupported,
	Message: "notifications need an app bundle; run from gofastr desktop build output",
}

var errNotAllowed = &desktop.Error{
	Code:    desktop.CodeUnsupported,
	Message: "notifications are not allowed for this app: the bundle is unsigned or the user declined them in System Settings",
}

var errPermissionUnanswered = errNotifyInternal("notification authorization timed out")

func errNotifyInternal(message string) error {
	return &desktop.Error{Code: desktop.CodeInternal, Message: message}
}

// waitForPerson lets a wait last until ctx ends or the person had modalTimeout to answer macOS.
func waitForPerson(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, modalTimeout, errPermissionUnanswered)
}

func waitEnded(ctx context.Context) error {
	if cause := context.Cause(ctx); cause == errPermissionUnanswered {
		return cause
	}
	return desktop.ErrCancelled
}

func appIsBundled() bool {
	bundle := objc.ID(objc.Send(objc.Class("NSBundle"), objc.Sel("mainBundle")))
	return bundle != 0 && objc.Send(bundle, objc.Sel("bundleIdentifier")) != 0
}

func notificationCenter() objc.ID {
	return objc.ID(objc.Send(objc.Class("UNUserNotificationCenter"), objc.Sel("currentNotificationCenter")))
}

// Outside a bundle currentNotificationCenter raises.
func (s *darwinShell) watchNotificationClicks(bridge objc.ID) {
	if !appIsBundled() {
		return
	}
	if _, err := objc.DlopenGlobal("/System/Library/Frameworks/UserNotifications.framework/UserNotifications"); err != nil {
		s.logger.Warn("desktop: notification clicks are not available", "error", err.Error())
		return
	}
	objc.Send(notificationCenter(), objc.Sel("setDelegate:"), uintptr(bridge))
}

func (s *darwinShell) Show(ctx context.Context, n desktop.Notification) error {
	s.recordNotification(n)
	if err := ctx.Err(); err != nil {
		return desktop.ErrCancelled
	}
	bundled := false
	if err := s.onMain(func() { bundled = appIsBundled() }); err != nil {
		return errNotifyInternal(desktop.InternalErrorMsg)
	}
	if !bundled {
		return errNeedsBundle
	}
	center := notificationCenter()
	if center == 0 {
		return errNotifyInternal(desktop.InternalErrorMsg)
	}

	ctx, stop := waitForPerson(ctx)
	defer stop()
	if err := s.takeNotifyTurn(ctx); err != nil {
		return err
	}
	defer s.endNotifyTurn()
	s.makeNotifyBlocks()
	granted, err := s.authorizeNotifications(ctx, func() error {
		return s.onMain(func() {
			objc.Send(center, objc.Sel("requestAuthorizationWithOptions:completionHandler:"), unAuthOptions, s.authBlock)
		})
	})
	if err != nil || !granted {
		return err
	}
	return s.addNotification(center, n)
}

// takeNotifyTurn waits behind a notification whose permission question is still open.
func (s *darwinShell) takeNotifyTurn(ctx context.Context) error {
	select {
	case s.notifyTurn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return waitEnded(ctx)
	}
}

func (s *darwinShell) endNotifyTurn() { <-s.notifyTurn }

func (s *darwinShell) makeNotifyBlocks() {
	s.notifyOnce.Do(func() {
		s.authRes = make(chan notifyResult, 1)
		s.addRes = make(chan notifyResult, 1)
		s.authBlock = objc.NewBlock(ffi.NewCallbackAnyThread(func(a *ffi.Args) uintptr {
			select {
			case s.authRes <- nsErrorResult(a.Int[1] != 0, objc.ID(a.Int[2])):
			default:
			}
			return 0
		}))
		s.addBlock = objc.NewBlock(ffi.NewCallbackAnyThread(func(a *ffi.Args) uintptr {
			select {
			case s.addRes <- nsErrorResult(true, objc.ID(a.Int[1])):
			default:
			}
			return 0
		}))
	})
	select {
	case <-s.authRes:
	default:
	}
	select {
	case <-s.addRes:
	default:
	}
}

func (s *darwinShell) authorizeNotifications(ctx context.Context, ask func() error) (granted bool, err error) {
	if err := ask(); err != nil {
		return false, errNotifyInternal(desktop.InternalErrorMsg)
	}
	select {
	case auth := <-s.authRes:
		return auth.granted, s.notifyError(auth, "desktop: notification authorization failed")
	case <-ctx.Done():
		return false, waitEnded(ctx)
	}
}

func (s *darwinShell) addNotification(center objc.ID, n desktop.Notification) error {
	id, err := notificationID()
	if err != nil {
		return errNotifyInternal(desktop.InternalErrorMsg)
	}
	request := objc.ID(objc.Send(objc.Class("UNNotificationRequest"),
		objc.Sel("requestWithIdentifier:content:trigger:"), uintptr(objc.NSString(id)), uintptr(notificationContent(n)), 0))
	if err := s.onMain(func() {
		objc.Send(center, objc.Sel("addNotificationRequest:withCompletionHandler:"), uintptr(request), s.addBlock)
	}); err != nil {
		return errNotifyInternal(desktop.InternalErrorMsg)
	}
	select {
	case added := <-s.addRes:
		return s.notifyError(added, "desktop: notification delivery failed")
	case <-time.After(notifTimeout):
		return errNotifyInternal("notification delivery timed out")
	}
}

func notificationContent(n desktop.Notification) objc.ID {
	content := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("UNMutableNotificationContent"), objc.Sel("alloc"))), objc.Sel("init")))
	objc.Send(content, objc.Sel("setTitle:"), uintptr(objc.NSString(n.Title)))
	if n.Subtitle != "" {
		objc.Send(content, objc.Sel("setSubtitle:"), uintptr(objc.NSString(n.Subtitle)))
	}
	if n.Body != "" {
		objc.Send(content, objc.Sel("setBody:"), uintptr(objc.NSString(n.Body)))
	}
	if info := notificationInfo(n.Path); info != 0 {
		objc.Send(content, objc.Sel("setUserInfo:"), uintptr(info))
	}
	return content
}

// A nil string in the dictionary would raise.
func notificationInfo(path string) objc.ID {
	value := objc.NSString(path)
	if path == "" || value == 0 {
		return 0
	}
	return objc.ID(objc.Send(objc.Class("NSDictionary"), objc.Sel("dictionaryWithObject:forKey:"),
		uintptr(value), uintptr(objc.NSString(notificationPathKey))))
}

const unPresentBannerListSound = 16 | 8 | 2

func bridgeWillPresentNotification(a *ffi.Args) uintptr {
	objc.CallBlock(a.Int[4], unPresentBannerListSound)
	return 0
}

func bridgeNotificationResponse(a *ffi.Args) uintptr {
	defer objc.CallBlock(a.Int[4], 0)
	s := activeShell.Load()
	if s == nil {
		return 0
	}
	defer func() {
		if v := recover(); v != nil {
			s.logger.Error("desktop: notification click panicked", "panic", textsafe.Recovered(v))
		}
	}()
	s.mu.Lock()
	onClick := s.onNotificationClick
	s.mu.Unlock()
	if n, ok := clickedNotification(objc.ID(a.Int[3])); ok && onClick != nil {
		onClick(n)
	}
	return 0
}

func clickedNotification(response objc.ID) (desktop.Notification, bool) {
	text := func(from objc.ID, attr string) string {
		return objc.GoString(objc.ID(objc.Send(from, objc.Sel(attr))))
	}
	if text(response, "actionIdentifier") != unDefaultAction {
		return desktop.Notification{}, false
	}
	content := response
	for _, step := range []string{"notification", "request", "content"} {
		content = objc.ID(objc.Send(content, objc.Sel(step)))
	}
	n := desktop.Notification{Title: text(content, "title"), Subtitle: text(content, "subtitle"), Body: text(content, "body")}
	info := objc.ID(objc.Send(content, objc.Sel("userInfo")))
	path := objc.ID(objc.Send(info, objc.Sel("objectForKey:"), uintptr(objc.NSString(notificationPathKey))))
	if path != 0 && objc.SendBool(path, objc.Sel("isKindOfClass:"), uintptr(objc.Class("NSString"))) {
		n.Path = objc.GoString(path)
	}
	return n, true
}

type notifyResult struct {
	granted    bool
	errText    string
	notAllowed bool
}

func (s *darwinShell) notifyError(r notifyResult, what string) error {
	if r.notAllowed {
		return errNotAllowed
	}
	if r.errText != "" {
		s.logger.Error(what, "error", r.errText)
		return errNotifyInternal(desktop.InternalErrorMsg)
	}
	return nil
}

func nsErrorResult(granted bool, e objc.ID) notifyResult {
	r := notifyResult{granted: granted}
	if e == 0 {
		return r
	}
	if desc := objc.ID(objc.Send(e, objc.Sel("localizedDescription"))); desc != 0 {
		r.errText = objc.GoString(desc)
	} else {
		r.errText = "unknown error"
	}
	if domain := objc.ID(objc.Send(e, objc.Sel("domain"))); domain != 0 && objc.GoString(domain) == "UNErrorDomain" {
		if code := objc.Send(e, objc.Sel("code")); code == 1 {
			r.notAllowed = true
		}
	}
	return r
}
