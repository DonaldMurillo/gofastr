//go:build darwin && (arm64 || amd64)

package macos

import (
	"cmp"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// WKNavigationActionPolicy and WKNavigationResponsePolicy share these values.
const (
	navigationCancel   uintptr = 0
	navigationAllow    uintptr = 1
	navigationDownload uintptr = 2
)

// WKPermissionDecision.
const (
	mediaPrompt uintptr = 0
	mediaGrant  uintptr = 1
	mediaDeny   uintptr = 2
)

const urlErrorCancelled = -999 // NSURLErrorCancelled

func webViewBridgeMethods() []objc.Method {
	becameDownload := ffi.NewCallback(bridgeBecameDownload)
	return []objc.Method{
		{
			Sel:   "webView:decidePolicyForNavigationAction:decisionHandler:",
			Types: "v@:@@@?",
			Fn:    ffi.NewCallback(bridgeDecideNavigation),
		},
		{
			Sel:   "webView:decidePolicyForNavigationResponse:decisionHandler:",
			Types: "v@:@@@?",
			Fn:    ffi.NewCallback(bridgeDecideResponse),
		},
		{
			Sel:   "webView:createWebViewWithConfiguration:forNavigationAction:windowFeatures:",
			Types: "@@:@@@@",
			Fn:    ffi.NewCallback(bridgeNewWindow),
		},
		{
			Sel:   "webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:",
			Types: "v@:@@@@?",
			Fn:    ffi.NewCallback(bridgeOpenPanel),
		},
		{
			Sel:   "webView:requestMediaCapturePermissionForOrigin:initiatedByFrame:type:decisionHandler:",
			Types: "v@:@@@q@?",
			Fn:    ffi.NewCallback(bridgeMediaPermission),
		},
		{
			Sel:   "webView:navigationAction:didBecomeDownload:",
			Types: "v@:@@@",
			Fn:    becameDownload,
		},
		{
			Sel:   "webView:navigationResponse:didBecomeDownload:",
			Types: "v@:@@@",
			Fn:    becameDownload,
		},
		{
			Sel:   "download:decideDestinationUsingResponse:suggestedFilename:completionHandler:",
			Types: "v@:@@@@?",
			Fn:    ffi.NewCallback(bridgeDownloadDestination),
		},
		{
			Sel:   "downloadDidFinish:",
			Types: "v@:@",
			Fn:    ffi.NewCallback(bridgeDownloadFinished),
		},
		{
			Sel:   "download:didFailWithError:resumeData:",
			Types: "v@:@@@",
			Fn:    ffi.NewCallback(bridgeDownloadFailed),
		},
	}
}

// setPagePreferences sets what every window's page gets, before its web view is made.
func setPagePreferences(config objc.ID) {
	prefs := objc.ID(objc.Send(config, objc.Sel("preferences")))
	objc.Send(prefs, objc.Sel("setTabFocusesLinks:"), 1)
	objc.Send(prefs, objc.Sel("setJavaScriptCanOpenWindowsAutomatically:"), 0)
}

func setPageDelegates(webView, bridge objc.ID) {
	objc.Send(webView, objc.Sel("setNavigationDelegate:"), uintptr(bridge))
	objc.Send(webView, objc.Sel("setUIDelegate:"), uintptr(bridge))
}

// answerWebKit calls handler exactly once with decide's answer, or with refusal when decide panics.
func answerWebKit(what string, handler, refusal uintptr, decide func(s *darwinShell) uintptr) {
	answer, s := refusal, activeShell.Load()
	defer func() {
		if r := recover(); r != nil {
			answer = refusal
			if s != nil {
				s.logger.Error("desktop: "+what+" panicked", "panic", textsafe.Recovered(r))
			}
		}
		objc.CallBlock(handler, answer)
	}()
	answer = decide(s)
}

func bridgeDecideNavigation(a *ffi.Args) uintptr {
	action := objc.ID(a.Int[3])
	answerWebKit("navigation policy", a.Int[4], navigationCancel, func(s *darwinShell) uintptr {
		if s != nil && objc.SendBool(action, objc.Sel("shouldPerformDownload")) {
			return s.downloadPolicy(requestURL(action))
		}
		if decideNavigation(s, action) {
			return navigationAllow
		}
		return navigationCancel
	})
	return 0
}

func decideNavigation(s *darwinShell, action objc.ID) bool {
	if s == nil || s.allowNavigation == nil || action == 0 {
		return true
	}
	frame := objc.ID(objc.Send(action, objc.Sel("targetFrame")))
	if frame == 0 || !objc.SendBool(frame, objc.Sel("isMainFrame")) {
		return true
	}
	raw := requestURL(action)
	if s.allowNavigation(raw) {
		return true
	}
	s.logger.Warn("desktop: refused a navigation off the app's origin", "host", desktop.NavigationHost(raw))
	return false
}

func requestURL(action objc.ID) string {
	return absoluteURL(objc.ID(objc.Send(action, objc.Sel("request"))))
}

// absoluteURL reads the URL of an NSURLRequest or an NSURLResponse.
func absoluteURL(message objc.ID) string {
	u := objc.ID(objc.Send(message, objc.Sel("URL")))
	return objc.GoString(objc.ID(objc.Send(u, objc.Sel("absoluteString"))))
}

func isWebURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (s *darwinShell) allowsURL(raw string) bool {
	return isWebURL(raw) && (s.allowNavigation == nil || s.allowNavigation(raw))
}

func (s *darwinShell) downloadPolicy(raw string) uintptr {
	raw = strings.TrimPrefix(raw, "blob:")
	if s.allowsURL(raw) {
		return navigationDownload
	}
	s.logger.Warn("desktop: refused a download off the app's origin", "host", desktop.NavigationHost(raw))
	return navigationCancel
}

func bridgeDecideResponse(a *ffi.Args) uintptr {
	webView, response := objc.ID(a.Int[2]), objc.ID(a.Int[3])
	answerWebKit("response policy", a.Int[4], navigationCancel, func(s *darwinShell) uintptr {
		content := objc.ID(objc.Send(response, objc.Sel("response")))
		shows := objc.SendBool(response, objc.Sel("canShowMIMEType")) && !isAttachment(content)
		if s == nil {
			if shows {
				return navigationAllow
			}
			return navigationCancel
		}
		if objc.SendBool(response, objc.Sel("isForMainFrame")) && s.endNewWindowLoad(webView) {
			shows = shows && isWebPage(content)
		}
		if shows {
			return navigationAllow
		}
		return s.downloadPolicy(absoluteURL(content))
	})
	return 0
}

func isAttachment(response objc.ID) bool {
	if !objc.SendBool(response, objc.Sel("isKindOfClass:"), uintptr(objc.Class("NSHTTPURLResponse"))) {
		return false
	}
	header := objc.Send(response, objc.Sel("valueForHTTPHeaderField:"), uintptr(objc.NSString("Content-Disposition")))
	kind, _, _ := strings.Cut(objc.GoString(objc.ID(header)), ";")
	return asciicase.EqualFold(strings.TrimSpace(kind), "attachment")
}

func isWebPage(response objc.ID) bool {
	switch asciicase.Lower(objc.GoString(objc.ID(objc.Send(response, objc.Sel("MIMEType"))))) {
	case "text/html", "application/xhtml+xml":
		return true
	}
	return false
}

func bridgeNewWindow(a *ffi.Args) uintptr {
	webView, action := objc.ID(a.Int[2]), objc.ID(a.Int[4])
	answerWebKit("new window", 0, 0, func(s *darwinShell) uintptr {
		if s != nil {
			s.openNewWindow(webView, action)
		}
		return 0
	})
	return 0
}

// openNewWindow answers a page's request for a new window without making one.
func (s *darwinShell) openNewWindow(webView, action objc.ID) {
	request := objc.ID(objc.Send(action, objc.Sel("request")))
	raw := absoluteURL(request)
	get := objc.GoString(objc.ID(objc.Send(request, objc.Sel("HTTPMethod")))) == "GET"
	switch {
	case get && s.allowsURL(raw) && s.allowsURL(frameURL(objc.ID(objc.Send(action, objc.Sel("sourceFrame"))))):
		s.beginNewWindowLoad(webView)
		objc.Send(webView, objc.Sel("loadRequest:"), uintptr(request))
	case get && isWebURL(raw) && !s.allowsURL(raw):
		s.openInBrowser(objc.ID(objc.Send(request, objc.Sel("URL"))))
	default:
		s.logger.Warn("desktop: refused a new window", "host", desktop.NavigationHost(raw))
	}
}

func (s *darwinShell) openInBrowser(u objc.ID) {
	if s.browse != nil {
		s.browse(u)
		return
	}
	workspace := objc.ID(objc.Send(objc.Class("NSWorkspace"), objc.Sel("sharedWorkspace")))
	if !objc.SendBool(workspace, objc.Sel("openURL:"), uintptr(u)) {
		s.logger.Warn("desktop: macOS could not open a link in the default browser")
	}
}

func (s *darwinShell) beginNewWindowLoad(webView objc.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.newWindowLoads == nil {
		s.newWindowLoads = map[objc.ID]bool{}
	}
	s.newWindowLoads[webView] = true
}

func (s *darwinShell) endNewWindowLoad(webView objc.ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	loading := s.newWindowLoads[webView]
	delete(s.newWindowLoads, webView)
	return loading
}

func bridgeOpenPanel(a *ffi.Args) uintptr {
	params := objc.ID(a.Int[3])
	answerWebKit("file panel", a.Int[5], 0, func(s *darwinShell) uintptr {
		if s == nil {
			return 0
		}
		var picked objc.ID
		err := s.runOpenPanel(func(panel objc.ID) {
			objc.Send(panel, objc.Sel("setAllowsMultipleSelection:"), boolArg(objc.SendBool(params, objc.Sel("allowsMultipleSelection"))))
			objc.Send(panel, objc.Sel("setCanChooseDirectories:"), boolArg(objc.SendBool(params, objc.Sel("allowsDirectories"))))
		}, func(urls objc.ID) { picked = urls })
		if err != nil {
			s.logger.Error("desktop: the file panel failed", "error", err)
		}
		return uintptr(picked)
	})
	return 0
}

func boolArg(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

func bridgeMediaPermission(a *ffi.Args) uintptr {
	origin, frame := objc.ID(a.Int[3]), objc.ID(a.Int[4])
	answerWebKit("media permission", a.Int[6], mediaDeny, func(s *darwinShell) uintptr {
		if s == nil {
			return mediaDeny
		}
		return s.mediaPermission(originURL(origin), frameURL(frame))
	})
	return 0
}

func (s *darwinShell) mediaPermission(origin, frame string) uintptr {
	switch {
	case s.appOrigin != nil && s.appOrigin(origin) && s.appOrigin(frame):
		return mediaGrant
	case s.allowsURL(origin) && s.allowsURL(frame):
		return mediaPrompt
	}
	s.logger.Warn("desktop: refused camera or microphone off the app's origin", "host", desktop.NavigationHost(frame))
	return mediaDeny
}

func frameURL(frame objc.ID) string {
	return originURL(objc.ID(objc.Send(frame, objc.Sel("securityOrigin"))))
}

// originURL spells a WKSecurityOrigin as a URL; its port is 0 for the scheme's default.
func originURL(origin objc.ID) string {
	raw := objc.GoString(objc.ID(objc.Send(origin, objc.Sel("protocol")))) + "://" +
		objc.GoString(objc.ID(objc.Send(origin, objc.Sel("host"))))
	if port := int(objc.Send(origin, objc.Sel("port"))); port != 0 {
		raw += ":" + strconv.Itoa(port)
	}
	return raw
}

func bridgeBecameDownload(a *ffi.Args) uintptr {
	if s, download := activeShell.Load(), objc.ID(a.Int[4]); s != nil && download != 0 {
		s.keepDownload(download)
	}
	return 0
}

// keepDownload retains download until it ends: WebKit holds neither it nor its delegate.
func (s *darwinShell) keepDownload(download objc.ID) {
	objc.Send(download, objc.Sel("retain"))
	s.mu.Lock()
	if s.downloads == nil {
		s.downloads = map[objc.ID]stagedDownload{}
	}
	s.downloads[download] = stagedDownload{}
	bridge := s.bridge
	s.mu.Unlock()
	objc.Send(download, objc.Sel("setDelegate:"), uintptr(bridge))
}

// stagedDownload is where a download is written and the file it replaces once whole; empty until the person picks one.
type stagedDownload struct{ dir, tempPath, finalPath string }

// stageDownload reserves a private folder beside finalPath: WKDownload refuses a path that exists, and the rename stays on one volume.
func (s *darwinShell) stageDownload(download objc.ID, finalPath string) (string, error) {
	info, err := os.Lstat(finalPath)
	if err == nil && info.IsDir() {
		return "", &os.PathError{Op: "replace", Path: finalPath, Err: os.ErrExist}
	}
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	dir, err := os.MkdirTemp(filepath.Dir(finalPath), ".gofastr-download-*")
	if err != nil {
		return "", err
	}
	staged := stagedDownload{dir: dir, tempPath: filepath.Join(dir, filepath.Base(finalPath)), finalPath: finalPath}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.downloads[download] = staged
	return staged.tempPath, nil
}

// endDownload replaces the chosen file when the download is whole, removes what was staged and releases the download.
func (s *darwinShell) endDownload(download objc.ID, whole bool) {
	s.mu.Lock()
	staged, kept := s.downloads[download]
	s.mu.Unlock()
	if !kept {
		return
	}
	if whole {
		if err := os.Rename(staged.tempPath, staged.finalPath); err != nil {
			s.logger.Error("desktop: a finished download could not be moved into place", "error", err)
		}
	}
	if err := os.RemoveAll(staged.dir); err != nil {
		s.logger.Warn("desktop: a download's temporary folder was not removed", "error", err)
	}
	s.mu.Lock()
	delete(s.downloads, download)
	s.mu.Unlock()
	objc.Send(download, objc.Sel("autorelease"))
}

// abandonDownloads ends the downloads still running when the app quits.
func (s *darwinShell) abandonDownloads() {
	s.mu.Lock()
	running := slices.Collect(maps.Keys(s.downloads))
	s.mu.Unlock()
	for _, download := range running {
		objc.Send(download, objc.Sel("setDelegate:"), 0)
		objc.Send(download, objc.Sel("cancel:"), 0)
		s.endDownload(download, false)
	}
}

// downloadName turns the name a page suggests into one the save panel may show.
func downloadName(suggested string) string {
	name := upload.SanitizeFilename(cmp.Or(suggested, "download"))
	if _, err := desktop.CheckFileDialog(desktop.OpenOptions{}, name); err != nil {
		return "download"
	}
	return name
}

func bridgeDownloadDestination(a *ffi.Args) uintptr {
	download, suggested := objc.ID(a.Int[2]), objc.ID(a.Int[4])
	answerWebKit("download destination", a.Int[5], 0, func(s *darwinShell) (destination uintptr) {
		if s == nil {
			return 0
		}
		defer func() {
			if destination == 0 {
				s.endDownload(download, false)
			}
		}()
		path, err := s.runSavePanel(downloadName(objc.GoString(suggested)))
		if err != nil {
			return 0
		}
		tempPath, err := s.stageDownload(download, path)
		if err != nil {
			s.logger.Error("desktop: the download cannot be saved to the chosen file", "error", err)
			return 0
		}
		return objc.Send(objc.Class("NSURL"), objc.Sel("fileURLWithPath:"), uintptr(objc.NSString(tempPath)))
	})
	return 0
}

func bridgeDownloadFinished(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		s.endDownload(objc.ID(a.Int[2]), true)
	}
	return 0
}

func bridgeDownloadFailed(a *ffi.Args) uintptr {
	s := activeShell.Load()
	if s == nil {
		return 0
	}
	if e := objc.ID(a.Int[3]); int(objc.Send(e, objc.Sel("code"))) != urlErrorCancelled {
		s.logger.Warn("desktop: a download failed", "error", objc.GoString(objc.ID(objc.Send(e, objc.Sel("localizedDescription")))))
	}
	s.endDownload(objc.ID(a.Int[2]), false)
	return 0
}
